package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/backup"
	"github.com/ar4mirez/lucy/internal/config"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/preflight"
	"runtime"
)

const preflightUsage = `Usage:
  lucy preflight --check [--json] [--socket <path>]

Checks what lucy needs and how this machine is set up (LUCY-OPS-002, LUCY-SEC-007), reading only:
it never runs sudo, installs or changes anything, and never starts, stops or inspects berth or any
container (tools are checked by their binaries).

  inventory    git, mise, a container runtime, berth, Claude Code at the version lucy runs, and the
               optional tools (herdr, tmux, tailscale, node)
  invariants   lucy's own directories and files closed to group and others and owned by you, the
               remote transport's addresses, and the audit chain
  incidents    the daemon answering (or a stale socket), the daemon's lock, no flight with two
               live runs, no lease past its expiry, and a recent backup
  host         disk encryption, a firewall, snapshots of /home, automatic OS updates

Each check is pass, warn, fail or unknown, with what to do. unknown means it could not be checked
without root or a running daemon; the fix names the command to run by hand. lucy preflight --check
exits 1 when any check fails.
`

func runPreflight(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "")
	asJSON := fs.Bool("json", false, "")
	sock := fs.String("socket", "", "")
	if code, ok := parseFlags(fs, args, preflightUsage, "lucy preflight --help", stdout, stderr); !ok {
		return code
	}
	if !*check {
		fmt.Fprint(stderr, "error: lucy preflight needs --check for now; installing and repairing come next\nhelp: run `lucy preflight --help`\n")
		return 2
	}
	env, closeEnv := realPreflightEnv(*sock)
	defer closeEnv()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	results := preflight.Check(ctx, env)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(results); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(stdout, "checks[%d]{area,id,status,detail}:\n", len(results))
		counts := map[preflight.Status]int{}
		for _, r := range results {
			counts[r.Status]++
			fmt.Fprintf(stdout, "  %s,%s,%s,%s\n", r.Area, r.ID, r.Status, untrusted(r.Detail))
		}
		for _, r := range results {
			if r.Status != preflight.Pass && r.Fix != "" {
				fmt.Fprintf(stdout, "fix %s/%s: %s\n", r.Area, r.ID, r.Fix) // lucy's own text
			}
		}
		fmt.Fprintf(stdout, "summary: %d pass, %d warn, %d fail, %d unknown\n", counts[preflight.Pass], counts[preflight.Warn],
			counts[preflight.Fail], counts[preflight.Unknown])
	}
	if preflight.Failed(results) {
		return 1
	}
	return 0
}

// realPreflightEnv is this machine, read-only, and the daemon when one answers on the socket.
func realPreflightEnv(sock string) (preflight.Env, func()) {
	env := preflight.Env{
		GOOS: runtime.GOOS, Euid: os.Geteuid(), LookPath: exec.LookPath, Lstat: os.Lstat,
		ReadFile: func(p string) ([]byte, error) { return os.ReadFile(p) }, // #nosec G304 -- fixed system paths from the checks' own table
		ReadDir:  os.ReadDir,
		Owner: func(fi os.FileInfo) (int, bool) {
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok {
				return 0, false
			}
			return int(st.Uid), true
		},
		Now: time.Now,
		Run: runProbe,
	}
	data, _ := eventstore.DataDir() // an unset home leaves these empty, and their checks pass as unused
	state, _ := eventstore.StateDir()
	if sock == "" {
		sock, _ = daemon.DefaultSocketPath()
	}
	runtimeDir, lockPath := "", ""
	if sock != "" {
		if abs, err := filepath.Abs(sock); err == nil {
			sock = abs
		}
		runtimeDir = filepath.Dir(sock)
		lockPath = filepath.Join(runtimeDir, daemon.LockFile)
	}
	db, _ := eventstore.DefaultPath()
	backups, _ := backup.Dir()
	cfgDir := ""
	if r, err := config.ResourcesDir(); err == nil {
		cfgDir = filepath.Dir(r)
	}
	vaultDir := ""
	if data != "" {
		vaultDir = filepath.Join(data, "vault")
	}
	remotes, _ := config.RemotesDir()
	env.Dirs = preflight.Dirs{Data: data, State: state, Config: cfgDir, Runtime: runtimeDir, Socket: sock, DB: db, Vault: vaultDir, Backups: backups,
		Remotes: remotes, Lock: lockPath}
	cfg, err := config.LoadDefault()
	env.RemoteErr = err
	env.RemoteListen = cfg.Remote.Listen
	closeFn := func() {}
	c := client.New(sock, "lucy-preflight", version)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := c.Status(ctx); err == nil {
		env.Daemon = daemonView{c}
		closeFn = c.Close
	} else {
		env.DaemonErr = err
		c.Close()
	}
	return env, closeFn
}

// runProbe runs one of the checks' fixed programs: no shell, a scrubbed environment, a timeout.
func runProbe(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- a fixed program and arguments from the preflight checks' own table
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LANG=C", "LC_ALL=C"}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output() // stdout only: shims and wrappers warn on stderr
	if err != nil {
		out = append(out, stderr.String()...)
	}
	if len(out) > 64<<10 {
		out = out[:64<<10]
	}
	return string(out), err
}

// daemonView reads the daemon for preflight, with queries only.
type daemonView struct{ c *client.Client }

func (d daemonView) Status(ctx context.Context) (api.Status, error) { return d.c.Status(ctx) }

func (d daemonView) Runs(ctx context.Context) ([]api.RunInfo, error) {
	var out []api.RunInfo
	var after int64
	for range 100 {
		page, err := d.c.Runs(ctx, api.RunsParams{After: after, Limit: 500})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Runs...)
		if !page.More {
			return out, nil
		}
		after = page.Next
	}
	return nil, fmt.Errorf("more than %d runs; read only the oldest", len(out))
}

func (d daemonView) Audit(ctx context.Context) (api.AuditReport, error) {
	var r api.AuditReport
	err := d.c.Call(ctx, api.MethodAudit, nil, &r)
	return r, err
}

func (d daemonView) Backups(ctx context.Context) (api.BackupList, error) {
	var l api.BackupList
	err := d.c.Call(ctx, api.MethodBackupList, api.NoParams{}, &l)
	return l, err
}
