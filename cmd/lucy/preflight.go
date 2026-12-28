package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/backup"
	"github.com/ar4mirez/lucy/internal/config"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/spec"
	"runtime"
)

const preflightUsage = `Usage:
  lucy preflight [--with <tool,...>] [--yes]
  lucy preflight --check [--json] [--socket <path>] [--resources <dir>]
  lucy preflight --repair [--yes] [--socket <path>]

lucy preflight installs the tools lucy runs (LUCY-OPS-001) from its embedded, pinned manifest,
through mise, in lucy's own space: mise's data, config, cache and state under lucy's data directory,
with each program linked into lucy's bin directory there. It never changes your mise config, your
shell files or your PATH, never runs sudo, and never installs mise, git or a container runtime
(lucy preflight --check checks those).

It shows its plan first: each tool, its pinned version, and whether lucy's space has it (install)
and links it in lucy's bin directory (link). It installs and links only after you say yes on a
terminal, or with --yes; without either it changes nothing. Each install
is recorded in preflight.log in lucy's state directory.

  --with <tool,...>   also install these optional tools (node, gh-axi, chrome-devtools-axi,
                      lavish-axi); an axi tool brings node with it
  --yes               install without asking

lucy preflight --check checks what lucy needs and how this machine is set up (LUCY-OPS-002, LUCY-SEC-007), reading only:
it never runs sudo, installs or changes anything, and never starts, stops or changes a container
(tools are checked by their binaries; containers are inspected through berth's read-only API).

  inventory    git, mise, a container runtime, berth, Claude Code at the version lucy runs, and the
               optional tools (herdr, tmux, tailscale, node)
  invariants   lucy's own directories and files closed to group and others and owned by you, the
               remote transport's addresses, and the audit chain
  incidents    the daemon answering (or a stale socket), the daemon's lock, no flight with two
               live runs, no lease past its expiry, and a recent backup
  containers   no token or credential in any org container lucy holds a Sandbox binding for
               (LUCY-CRED-005): variables by name and value kind, and mounts. No value is read.
               A container that is stopped, or anything berth could not see, is unknown.
  egress       whether berth supports held narrowings and which holder and set it reports,
               and whether the firewall is off
  checkouts    one check per Runway with a repository in an org bound to a container: berth 0.17.0
               or newer serves it, the repository is registered for the org, and the managed
               checkout lucy runner registers for the Runway is there and valid
  host         disk encryption, a firewall, snapshots of /home, automatic OS updates

Each check is pass, warn, fail or unknown, with what to do. unknown means it could not be checked
without root or a running daemon; the fix names the command to run by hand. lucy preflight --check
exits 1 when any check fails. unknown is not a pass: a container is shown clean only by pass.

  --resources <dir>   the resources the daemon loads, when not lucy's default directory

lucy preflight --repair repairs only what lucy owns: the modes of lucy's own directories and files
(taking away group and other bits, on paths that are yours and not symlinks), a stale socket (removed
while holding the daemon's lock, only when no daemon answers on it), and the pinned tools in lucy's
space (installed or relinked). It shows its plan first, with what it leaves to you, and repairs only
after a yes on a terminal, or with --yes; each repair is recorded in preflight.log. It then checks
again and exits 1 when any check still fails.
`

func runPreflight(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("preflight", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "")
	asJSON := fs.Bool("json", false, "")
	sock := fs.String("socket", "", "")
	with := fs.String("with", "", "")
	resources := fs.String("resources", "", "")
	yes := fs.Bool("yes", false, "")
	repair := fs.Bool("repair", false, "")
	if code, ok := parseFlags(fs, args, preflightUsage, "lucy preflight --help", stdout, stderr); !ok {
		return code
	}
	if *repair {
		if *check || *with != "" || *asJSON || *resources != "" {
			fmt.Fprint(stderr, "error: --repair takes only --yes and --socket\nhelp: run `lucy preflight --help`\n")
			return 2
		}
		return runPreflightRepair(*sock, *yes, stdout, stderr)
	}
	if !*check {
		if *asJSON || *sock != "" || *resources != "" {
			fmt.Fprint(stderr, "error: --json, --socket and --resources go with --check\nhelp: run `lucy preflight --help`\n")
			return 2
		}
		return runPreflightInstall(*with, *yes, stdout, stderr)
	}
	if *with != "" || *yes {
		fmt.Fprint(stderr, "error: --check only reads; --with and --yes go with lucy preflight alone\nhelp: run `lucy preflight --help`\n")
		return 2
	}
	env, closeEnv := realPreflightEnv(*sock)
	defer closeEnv()
	env.Containers = preflightContainers(*resources)
	// audit.verify may take its own deadline on top of the other checks'.
	ctx, cancel := context.WithTimeout(context.Background(), api.AuditVerifyTimeout+2*time.Minute)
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

// runPreflightInstall plans, asks, and installs lucy's pinned tools in lucy's own mise space.
func runPreflightInstall(with string, yes bool, stdout, stderr io.Writer) int {
	tools, err := preflight.Select(strings.Split(with, ","))
	if err != nil {
		fmt.Fprintf(stderr, "error: --with %v\nhelp: run `lucy preflight --help`\n", err)
		return 2
	}
	data, err := eventstore.DataDir()
	if err == nil && data == "" {
		err = errors.New("no data directory")
	}
	if err != nil {
		fmt.Fprintf(stderr, "error: lucy's data directory: %v\nhelp: set HOME or XDG_DATA_HOME\n", err)
		return 1
	}
	state, err := eventstore.StateDir()
	if err != nil {
		fmt.Fprintf(stderr, "error: lucy's state directory: %v\nhelp: set HOME or XDG_STATE_HOME\n", err)
		return 1
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	probe := preflight.Env{LookPath: exec.LookPath, Run: probeRunner("")}
	if r := preflight.CheckMise(ctx, probe); r.Status != preflight.Pass {
		fmt.Fprintf(stderr, "error: %s\nhelp: %s; lucy preflight installs through mise and never installs mise itself\n", r.Detail, r.Fix)
		return 1
	}
	misePath, _ := exec.LookPath("mise")
	space := preflight.SpaceIn(data)
	m := preflight.Mise{Space: space, Run: miseRunner(misePath, 15*time.Minute), Path: os.Getenv("PATH"), Home: os.Getenv("HOME")}
	plan, err := preflight.Plan(ctx, m, tools)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: run `lucy preflight --check`\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "space: %s\nbin: %s\n", untrusted(space.Home), untrusted(space.Bin))
	fmt.Fprintf(stdout, "plan[%d]{tool,version,action}:\n", len(plan))
	installs, links := 0, 0
	for _, s := range plan {
		fmt.Fprintf(stdout, "  %s,%s,%s\n", s.Tool.Name, s.Tool.Version, s.Action)
		switch s.Action {
		case "install":
			installs++
		case "link":
			links++
		}
	}
	if installs+links == 0 {
		fmt.Fprint(stdout, "nothing to install: lucy's space has every pinned tool, linked in its bin directory\nhelp: run `lucy preflight --check`\n")
		return 0
	}
	if ok, code := confirm(ctx, yes, fmt.Sprintf("install %d tools and relink %d in lucy's space?", installs, links), "nothing installed",
		"run `lucy preflight --yes` to install the tools above; it never changes your mise config, shell files or PATH", stdout); !ok {
		return code
	}
	logPath := filepath.Join(state, "preflight.log")
	if err := preflight.Apply(ctx, m, plan, logPath, time.Now); err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: nothing outside %s and %s changed; each install is recorded in %s\n", err, space.Home, space.Bin, logPath)
		return 1
	}
	fmt.Fprintf(stdout, "installed %d tools, relinked %d\nhelp: lucy runs its programs from %s and never adds it to your PATH; run `lucy preflight --check`\n", installs, links, untrusted(space.Bin))
	return 0
}

// confirm asks question on a terminal, unless yes. When it is not to go ahead it has said so, with
// nothing and hint, and code is the exit code: 0, or 130 when interrupted.
func confirm(ctx context.Context, yes bool, question, nothing, hint string, stdout io.Writer) (bool, int) {
	if yes {
		return true, 0
	}
	if !stdinIsTerminal() {
		fmt.Fprintf(stdout, "%s\nhelp: %s\n", nothing, hint)
		return false, 0
	}
	fmt.Fprintf(stdout, "%s [y/N] ", question)
	answer, in := make(chan string, 1), bufio.NewReader(stdin)
	go func() {
		line, _ := in.ReadString('\n')
		answer <- line
	}()
	var line string
	select {
	case line = <-answer:
	case <-ctx.Done():
		fmt.Fprintf(stdout, "\n%s: interrupted\n", nothing)
		return false, 130
	}
	if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
		fmt.Fprintf(stdout, "%s\nhelp: %s\n", nothing, hint)
		return false, 0
	}
	return true, 0
}

// runPreflightRepair plans, asks, and repairs what lucy owns, then checks again.
func runPreflightRepair(sock string, yes bool, stdout, stderr io.Writer) int {
	state, err := eventstore.StateDir()
	if err != nil {
		fmt.Fprintf(stderr, "error: lucy's state directory: %v\nhelp: set HOME or XDG_STATE_HOME\n", err)
		return 1
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	env, closeEnv := realPreflightEnv(sock)
	results := preflight.Check(ctx, env)
	closeEnv()
	// The tools: lucy's installed and required ones, through the install plan, when mise is there.
	var m preflight.Mise
	var plan []preflight.Step
	if misePath, err := exec.LookPath("mise"); err == nil && env.Dirs.Space != "" {
		m = preflight.Mise{Space: preflight.Space{Home: env.Dirs.Space, Bin: env.Dirs.Bin}, Run: miseRunner(misePath, 15*time.Minute),
			Path: os.Getenv("PATH"), Home: os.Getenv("HOME")}
		if installed, err := m.Installed(ctx); err == nil {
			plan, err = preflight.Plan(ctx, m, preflight.SelectInstalled(installed))
			if err != nil {
				plan = nil
			}
		}
	}
	repairs := preflight.PlanRepair(env, plan)
	covered := map[string]bool{}
	fmt.Fprintf(stdout, "repairs[%d]{check,action,path}:\n", len(repairs))
	for _, r := range repairs {
		covered[r.Check] = true
		if r.Kind == "socket" {
			covered["invariants/socket"] = true // removed, so its mode does not matter
		}
		fmt.Fprintf(stdout, "  %s,%s,%s\n", r.Check, r.Action, untrusted(r.Path))
	}
	var left []preflight.Result
	for _, r := range results {
		if (r.Status == preflight.Fail || r.Status == preflight.Warn) && !covered[r.Area+"/"+r.ID] {
			left = append(left, r)
		}
	}
	if len(left) > 0 {
		fmt.Fprintf(stdout, "left[%d]{check,status,detail}: (not lucy's to repair)\n", len(left))
		for _, r := range left {
			fmt.Fprintf(stdout, "  %s/%s,%s,%s\n", r.Area, r.ID, r.Status, untrusted(r.Detail))
		}
		for _, r := range left {
			if r.Fix != "" {
				fmt.Fprintf(stdout, "fix %s/%s: %s\n", r.Area, r.ID, r.Fix) // lucy's own text
			}
		}
	}
	if len(repairs) == 0 {
		fmt.Fprint(stdout, "nothing lucy can repair\n")
		if preflight.Failed(results) {
			return 1
		}
		return 0
	}
	if ok, code := confirm(ctx, yes, fmt.Sprintf("make these %d repairs?", len(repairs)), "nothing repaired",
		"run `lucy preflight --repair --yes` to make the repairs above; they touch only lucy's own paths and space", stdout); !ok {
		return code
	}
	logPath := filepath.Join(state, "preflight.log")
	if err := preflight.ApplyRepairs(ctx, env, m, repairs, plan, daemon.ClearStaleSocket, os.Getenv("HOME"), logPath, time.Now); err != nil {
		fmt.Fprintf(stderr, "error: %v\nhelp: each repair is recorded in %s; run `lucy preflight --check`\n", err, logPath)
		return 1
	}
	env, closeEnv = realPreflightEnv(sock)
	defer closeEnv()
	after := preflight.Check(ctx, env)
	counts := map[preflight.Status]int{}
	for _, r := range after {
		counts[r.Status]++
	}
	fmt.Fprintf(stdout, "repaired %d\nsummary: %d pass, %d warn, %d fail, %d unknown\n", len(repairs), counts[preflight.Pass], counts[preflight.Warn],
		counts[preflight.Fail], counts[preflight.Unknown])
	if preflight.Failed(after) {
		fmt.Fprint(stdout, "help: run `lucy preflight --check` for what is left\n")
		return 1
	}
	return 0
}

// miseRunner runs mise in lucy's space: no shell, the space's environment only, a timeout. It
// returns standard output, and on failure the end of standard error, where mise says why.
func miseRunner(mise string, timeout time.Duration) func(ctx context.Context, env []string, dir string, args ...string) (string, error) {
	return func(ctx context.Context, env []string, dir string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, mise, args...) // #nosec G204 -- mise from PATH, with lucy's own subcommands and pinned tool@version arguments
		cmd.Env, cmd.Dir = env, dir
		var out, errOut tailBuffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		if err := cmd.Run(); err != nil {
			return out.String() + errOut.String(), err
		}
		return out.String(), nil
	}
}

// tailBuffer keeps the last 64 KiB written to it.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if over := len(t.b) - 64<<10; over > 0 {
		t.b = t.b[over:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.b) }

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
		Resolve: func(p string) string {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				return r
			}
			return p
		},
	}
	data, _ := eventstore.DataDir() // an unset home leaves these empty, and their checks pass as unused
	var space preflight.Space
	if data != "" {
		space = preflight.SpaceIn(data)
		if misePath, err := exec.LookPath("mise"); err == nil {
			m := preflight.Mise{Space: space, Run: miseRunner(misePath, 10*time.Second), Path: os.Getenv("PATH"), Home: os.Getenv("HOME")}
			env.Tools, env.Linked = m.Installed, m.Linked
		}
	}
	env.LookPath = func(name string) (string, error) { // lucy's own link first, as lucy launches it
		if p, ok := space.Program(name); ok {
			return p, nil
		}
		return exec.LookPath(name)
	}
	probe := probeRunner(space.Bin)
	env.Run = func(ctx context.Context, name string, args ...string) (string, error) {
		if p, err := env.LookPath(name); err == nil {
			name = p
		}
		return probe(ctx, name, args...)
	}
	state, _ := eventstore.StateDir()
	named := sock != ""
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
		Remotes: remotes, Lock: lockPath, Space: space.Home, Bin: space.Bin, Named: named}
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

// probeRunner runs one of the checks' fixed programs: no shell, a scrubbed environment with lucy's
// bin directory first on PATH, a timeout.
func probeRunner(bin string) func(ctx context.Context, name string, args ...string) (string, error) {
	path := os.Getenv("PATH")
	if bin != "" {
		path = bin + string(os.PathListSeparator) + path
	}
	return func(ctx context.Context, name string, args ...string) (string, error) {
		return runProbe(ctx, path, name, args...)
	}
}

func runProbe(ctx context.Context, path, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if p, err := lookPathIn(path, name); err == nil {
		name = p
	}
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- a fixed program and arguments from the preflight checks' own table
	cmd.Env = []string{"PATH=" + path, "HOME=" + os.Getenv("HOME"), "LANG=C", "LC_ALL=C"}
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

// lookPathIn finds name in a PATH-style list of directories.
func lookPathIn(path, name string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		return name, nil
	}
	for _, dir := range filepath.SplitList(path) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 { // #nosec G703 -- a program lookup in the PATH lucy builds; only stat, nothing opened
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

// preflightContainers reads the org containers lucy holds a Sandbox binding for from the resources
// directory, the default one when empty, as the daemon does: only admitted resources, and one
// binding per org.
func preflightContainers(resources string) func() (preflight.Containers, error) {
	return func() (preflight.Containers, error) {
		set, err := loadResources(resources)
		if err != nil {
			return preflight.Containers{}, err
		}
		dir := set.Dir
		out := preflight.Containers{Dir: dir, Refused: set.Invalid()}
		admitted := set.Admitted()
		gateways, _ := gateway.Bindings(admitted)
		bound, gatewayBound := map[string][]spec.Resource{}, map[string]bool{}
		for _, r := range admitted {
			if r.Kind != "AdapterBinding" {
				continue
			}
			switch r.Spec["interface"] {
			case sandbox.Interface:
				bound[r.Metadata.Namespace] = append(bound[r.Metadata.Namespace], r)
			case gateway.Interface:
				if r.Spec["type"] == gateway.BindingType {
					gatewayBound[r.Metadata.Namespace] = true
				}
			}
		}
		runways := map[string][]preflight.ContainerRunway{}
		for _, r := range admitted {
			if repo, _ := r.Spec["repository"].(string); r.APIVersion == spec.LucyAPIVersion && r.Kind == "Runway" && repo != "" {
				runways[r.Metadata.Namespace] = append(runways[r.Metadata.Namespace], preflight.ContainerRunway{Name: r.Metadata.Name, Repository: repo})
			}
		}
		for _, org := range slices.Sorted(maps.Keys(bound)) {
			c := preflight.Container{Org: org, Runways: runways[org]}
			slices.SortFunc(c.Runways, func(a, b preflight.ContainerRunway) int { return strings.Compare(a.Name, b.Name) })
			if b, ok := gateways[org]; ok {
				for _, rt := range b.Routes {
					c.Secrets = append(c.Secrets, rt.Credential)
					if rt.GitHubApp != nil {
						c.Secrets = append(c.Secrets, rt.GitHubApp.AppIDEntry, rt.GitHubApp.PrivateKeyEntry)
					}
				}
			} else {
				c.SecretsUnread = gatewayBound[org]
			}
			prov, _, err := sandbox.Providers{berth.Type: berth.Open}.OpenOrg(admitted, org)
			switch {
			case err != nil:
				c.Problem = err.Error()
			default:
				c.Checkouts, _ = prov.(sandbox.Checkouts)
				c.Egress, _ = prov.(sandbox.EgressReader)
				if in, ok := prov.(sandbox.Inspector); ok {
					c.Inspector = in
				} else {
					c.Problem = "its Sandbox provider cannot inspect a container"
				}
			}
			out.Orgs = append(out.Orgs, c)
		}
		return out, nil
	}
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
