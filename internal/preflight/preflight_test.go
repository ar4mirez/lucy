package preflight_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/preflight"
)

// The oracle is LUCY-OPS-002 and LUCY-SEC-007 as planned: --check reads only; each check is pass,
// warn, fail or unknown with what to do; tools are checked by their binaries; lucy's paths must be
// closed to group and others and owned by the user; the incident classes come from the daemon's
// records; the host baseline is a warning when not met and unknown when it needs root.

var now = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// fakeEnv is a machine described by its programs (name -> output, or missing), files and daemon.
func fakeEnv(t *testing.T, goos string, progs map[string]string, files map[string]string) preflight.Env {
	t.Helper()
	return preflight.Env{
		GOOS: goos, Euid: os.Geteuid(), Now: func() time.Time { return now },
		LookPath: func(name string) (string, error) {
			if _, ok := progs[name]; ok {
				return "/usr/bin/" + name, nil
			}
			for k := range progs {
				if strings.HasPrefix(k, name+" ") {
					return "/usr/bin/" + name, nil
				}
			}
			return "", errors.New("not found")
		},
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			if out, ok := progs[name+" "+strings.Join(args, " ")]; ok {
				return out, nil
			}
			if out, ok := progs[name]; ok {
				return out, nil
			}
			return "", errors.New("exit status 1")
		},
		Lstat:   os.Lstat,
		ReadDir: os.ReadDir,
		ReadFile: func(p string) ([]byte, error) {
			if s, ok := files[p]; ok {
				return []byte(s), nil
			}
			return nil, os.ErrNotExist
		},
		Owner: func(fi os.FileInfo) (int, bool) {
			st, ok := fi.Sys().(*syscall.Stat_t)
			return int(st.Uid), ok
		},
	}
}

func byID(rs []preflight.Result) map[string]preflight.Result {
	m := map[string]preflight.Result{}
	for _, r := range rs {
		m[r.Area+"/"+r.ID] = r
	}
	return m
}

func TestInventory(t *testing.T) {
	env := fakeEnv(t, "linux", map[string]string{
		"git --version": "git version 2.37.1", "mise --version": "2026.11.12 linux-x64", "podman": "",
		"claude --version": "2.1.0 (Claude Code)", "tmux": "",
	}, nil)
	m := byID(preflight.Check(context.Background(), env))
	for id, want := range map[string]preflight.Status{
		"inventory/git": preflight.Fail, "inventory/mise": preflight.Pass, "inventory/container-runtime": preflight.Pass,
		"inventory/berth": preflight.Fail, "inventory/claude-code": preflight.Fail, "inventory/tmux": preflight.Pass, "inventory/herdr": preflight.Pass,
	} {
		if m[id].Status != want {
			t.Errorf("%s: %s %q", id, m[id].Status, m[id].Detail)
		}
	}
	if !strings.Contains(m["inventory/git"].Detail, "2.37.1 is older than the 2.38.0") || !strings.Contains(m["inventory/container-runtime"].Detail, "podman") ||
		!strings.Contains(m["inventory/claude-code"].Detail, claudecode.Pinned) || m["inventory/berth"].Fix == "" {
		t.Errorf("details: %+v", m)
	}
	env = fakeEnv(t, "linux", map[string]string{"git --version": "git version 2.56.0", "claude --version": "warning\n" + claudecode.Pinned + " (Claude Code)", "berth": ""}, nil)
	m = byID(preflight.Check(context.Background(), env))
	// berth on PATH but not in lucy's space: its version is unknown without running it, a warning.
	if m["inventory/git"].Status != preflight.Pass || m["inventory/berth"].Status != preflight.Warn || m["inventory/mise"].Status != preflight.Fail ||
		m["inventory/container-runtime"].Status != preflight.Fail {
		t.Fatalf("second machine: %+v", m)
	}
	// A version claude cannot report is unknown, not a wrong version.
	if m["inventory/claude-code"].Status != preflight.Unknown {
		t.Fatalf("claude: %+v", m["inventory/claude-code"])
	}
}

func TestInvariants(t *testing.T) {
	root := t.TempDir()
	mk := func(name string, mode os.FileMode, dir bool) string {
		p := filepath.Join(root, name)
		var err error
		if dir {
			err = os.Mkdir(p, mode)
		} else {
			err = os.WriteFile(p, nil, mode)
		}
		if err == nil {
			err = os.Chmod(p, mode)
		}
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	env := fakeEnv(t, "linux", nil, nil)
	env.Dirs = preflight.Dirs{Data: mk("data", 0o700, true), State: mk("state", 0o755, true), DB: mk("lucy.db", 0o644, false),
		Config: filepath.Join(root, "missing"), Vault: mk("vault", 0o700, true)}
	link := filepath.Join(root, "runtime")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	env.Dirs.Runtime = link
	env.RemoteListen = []string{"0.0.0.0:7443"}
	m := byID(preflight.Check(context.Background(), env))
	for id, want := range map[string]preflight.Status{
		"invariants/data-dir": preflight.Pass, "invariants/state-dir": preflight.Fail, "invariants/database": preflight.Fail,
		"invariants/config-dir": preflight.Pass, "invariants/runtime-dir": preflight.Fail, "invariants/remote-binds": preflight.Fail,
		"invariants/audit-chain": preflight.Unknown,
	} {
		if m[id].Status != want {
			t.Errorf("%s: %s %q", id, m[id].Status, m[id].Detail)
		}
	}
	if !strings.Contains(m["invariants/state-dir"].Fix, "chmod 0700") || !strings.Contains(m["invariants/database"].Fix, "chmod 0600") {
		t.Errorf("fixes: %q %q", m["invariants/state-dir"].Fix, m["invariants/database"].Fix)
	}
	if !preflight.Failed(preflight.Check(context.Background(), env)) {
		t.Fatal("Failed missed a failing check")
	}

	// The config directory holds settings: open to others it is a warning. remotes/ inside it holds
	// credentials: the directory 0700 and each remote's file 0600 and the user's, or a fail.
	cfg := mk("config", 0o755, true)
	remotes := mk("config/remotes", 0o700, true)
	mk("config/remotes/home.json", 0o600, false)
	mk("config/remotes/work.json", 0o640, false)
	mk("config/remotes/notes.txt", 0o644, false)
	env = fakeEnv(t, "linux", nil, nil)
	env.Dirs = preflight.Dirs{Config: cfg, Remotes: remotes}
	m = byID(preflight.Check(context.Background(), env))
	for id, want := range map[string]preflight.Status{
		"invariants/config-dir": preflight.Warn, "invariants/remotes-dir": preflight.Pass,
		"invariants/remote:home.json": preflight.Pass, "invariants/remote:work.json": preflight.Fail,
	} {
		if m[id].Status != want {
			t.Errorf("%s: %s %q", id, m[id].Status, m[id].Detail)
		}
	}
	if m["invariants/config-dir"].Fix != "chmod 700 "+cfg {
		t.Errorf("config fix: %q", m["invariants/config-dir"].Fix)
	}
	if _, ok := m["invariants/remote:notes.txt"]; ok {
		t.Error("a non-.json file in remotes/ was checked as a remote")
	}
	if err := os.Chmod(remotes, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(remotes, "work.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	m = byID(preflight.Check(context.Background(), env))
	if m["invariants/remotes-dir"].Status != preflight.Fail || m["invariants/remote:work.json"].Status != preflight.Pass {
		t.Fatalf("remotes open to the group: %+v %+v", m["invariants/remotes-dir"], m["invariants/remote:work.json"])
	}
}

type fakeDaemon struct {
	runs    []api.RunInfo
	audit   api.AuditReport
	backups api.BackupList
	err     error // Audit's
}

func (d fakeDaemon) Status(context.Context) (api.Status, error) {
	return api.Status{ServerVersion: "1.2.3", PID: 7, UptimeSeconds: 60}, nil
}
func (d fakeDaemon) Runs(context.Context) ([]api.RunInfo, error)     { return d.runs, nil }
func (d fakeDaemon) Audit(context.Context) (api.AuditReport, error)  { return d.audit, d.err }
func (d fakeDaemon) Backups(context.Context) (api.BackupList, error) { return d.backups, nil }

func TestIncidents(t *testing.T) {
	env := fakeEnv(t, "linux", nil, nil)
	// A socket with no daemon behind it is stale.
	sock := filepath.Join(t.TempDir(), "lucy.sock")
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env.Dirs.Socket = sock
	env.DaemonErr = fmt.Errorf("%w (no daemon at %s)", client.ErrNotRunning, sock)
	m := byID(preflight.Check(context.Background(), env))
	if m["incidents/daemon"].Status != preflight.Fail || !strings.Contains(m["incidents/daemon"].Detail, "stale socket") ||
		m["incidents/duplicate-runs"].Status != preflight.Unknown {
		t.Fatalf("no daemon: %+v", m)
	}
	// A daemon that is slow or refuses the call is still there: unknown, with the error, not stale.
	env.DaemonErr = context.DeadlineExceeded
	m = byID(preflight.Check(context.Background(), env))
	if m["incidents/daemon"].Status != preflight.Unknown || !strings.Contains(m["incidents/daemon"].Detail, "deadline exceeded") {
		t.Fatalf("a slow daemon: %+v", m["incidents/daemon"])
	}
	env.DaemonErr = nil
	env.Daemon = fakeDaemon{
		runs: []api.RunInfo{
			{Run: "f1#1", Org: "acme", Flight: "f1", State: "leased", ExpiresAt: now.Add(-5 * time.Minute)},
			{Run: "f1#2", Org: "acme", Flight: "f1", State: "queued"},
			{Run: "f2#1", Org: "acme", Flight: "f2", State: "done"},
		},
		audit:   api.AuditReport{Verified: false, BrokenAtSeq: 12, Reason: "hash mismatch"},
		backups: api.BackupList{Backups: []api.BackupInfo{{File: "b", At: now.Add(-30 * time.Hour)}}},
	}
	m = byID(preflight.Check(context.Background(), env))
	for id, want := range map[string]preflight.Status{
		"incidents/daemon": preflight.Pass, "incidents/duplicate-runs": preflight.Fail, "incidents/expired-leases": preflight.Warn,
		"incidents/backups": preflight.Warn, "invariants/audit-chain": preflight.Fail,
	} {
		if m[id].Status != want {
			t.Errorf("%s: %s %q", id, m[id].Status, m[id].Detail)
		}
	}
	env.Daemon = fakeDaemon{audit: api.AuditReport{Verified: true, Entries: 40}, backups: api.BackupList{Backups: []api.BackupInfo{{At: now.Add(-2 * time.Hour)}}}}
	m = byID(preflight.Check(context.Background(), env))
	if m["incidents/duplicate-runs"].Status != preflight.Pass || m["incidents/backups"].Status != preflight.Pass || m["invariants/audit-chain"].Status != preflight.Pass {
		t.Fatalf("a healthy daemon: %+v", m)
	}
	// A verify that ran out of time, at the daemon or the client, is unknown and says so: never a
	// pass, and never a broken chain.
	for _, err := range []error{api.NewError(api.CodeTimeout, "the call took longer than its deadline"), context.DeadlineExceeded} {
		env.Daemon = fakeDaemon{err: err}
		r := byID(preflight.Check(context.Background(), env))["invariants/audit-chain"]
		if r.Status != preflight.Unknown || !strings.Contains(r.Detail, "timed out, so the chain was not checked") {
			t.Fatalf("a verify that timed out (%v): %+v", err, r)
		}
	}
}

func TestDaemonLock(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "lucy.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(lock)
	if err != nil {
		t.Fatal(err)
	}
	st := fi.Sys().(*syscall.Stat_t)
	dev := uint64(st.Dev) // #nosec G115 -- a device number, int32 on macOS
	inode := fmt.Sprintf("%02x:%02x:%d", unix.Major(dev), unix.Minor(dev), st.Ino)
	held := func(pid int) string {
		return fmt.Sprintf("1: POSIX  ADVISORY  WRITE 99 00:00:1 0 EOF\n2: FLOCK  ADVISORY  WRITE %d %s 0 EOF\n2: -> FLOCK  ADVISORY  WRITE 5 %s 0 EOF\n", pid, inode, inode)
	}
	const live, gone = 4242, 4343
	check := func(goos, locks string, daemon preflight.Daemon, daemonErr error) []preflight.Result {
		t.Helper()
		files := map[string]string{}
		if locks != "" {
			files["/proc/locks"] = locks
		}
		env := fakeEnv(t, goos, nil, files)
		env.Lstat = func(p string) (os.FileInfo, error) {
			if p == fmt.Sprintf("/proc/%d", live) {
				return os.Lstat(lock)
			}
			if strings.HasPrefix(p, "/proc/") {
				return nil, os.ErrNotExist
			}
			return os.Lstat(p)
		}
		env.Dirs = preflight.Dirs{Lock: lock, Socket: "/run/lucy.sock"}
		env.Daemon, env.DaemonErr = daemon, daemonErr
		return preflight.Check(context.Background(), env)
	}
	ok := fakeDaemon{audit: api.AuditReport{Verified: true}}
	refused := fmt.Errorf("%w (no daemon at /run/lucy.sock)", client.ErrNotRunning)
	for name, c := range map[string]struct {
		goos, locks string
		daemon      preflight.Daemon
		daemonErr   error
		want        preflight.Status
		detail      string
	}{
		"held, the daemon answers":  {"linux", held(live), ok, nil, preflight.Pass, "pid 4242"},
		"held, nothing listens":     {"linux", held(live), nil, refused, preflight.Fail, "a daemon (pid 4242) holds the lock but does not answer on /run/lucy.sock"},
		"held, the daemon is busy":  {"linux", held(live), nil, context.DeadlineExceeded, preflight.Unknown, "pid 4242"},
		"held by a missing pid":     {"linux", held(gone), nil, refused, preflight.Unknown, "not running"},
		"not held":                  {"linux", "1: POSIX  ADVISORY  WRITE 99 00:00:1 0 EOF\n", nil, refused, preflight.Unknown, "not running"},
		"/proc/locks unreadable":    {"linux", "", nil, refused, preflight.Unknown, "/proc/locks"},
		"macOS, no daemon answers":  {"darwin", "", nil, refused, preflight.Unknown, "not running"},
		"macOS, the daemon answers": {"darwin", "", ok, nil, preflight.Pass, "answers"},
	} {
		rs := check(c.goos, c.locks, c.daemon, c.daemonErr)
		r := byID(rs)["incidents/daemon-lock"]
		if r.Status != c.want || !strings.Contains(r.Detail, c.detail) {
			t.Errorf("%s: %+v", name, r)
		}
		if c.want == preflight.Fail && r.Fix != "stop it, then start lucy daemon" {
			t.Errorf("%s: fix %q", name, r.Fix)
		}
		if c.locks == "" && c.goos == "linux" && !strings.Contains(r.Fix, "cat /proc/locks") {
			t.Errorf("%s: fix %q", name, r.Fix)
		}
		if c.goos == "darwin" && c.daemon == nil && r.Fix != "check by hand: lsof "+lock {
			t.Errorf("%s: fix %q", name, r.Fix)
		}
		// A busy daemon is still there: nothing but the fake machine's missing tools fails.
		if errors.Is(c.daemonErr, context.DeadlineExceeded) {
			if !strings.Contains(r.Detail, "deadline exceeded") {
				t.Errorf("%s: detail %q", name, r.Detail)
			}
			for _, x := range rs {
				if x.Area != "inventory" && x.Status == preflight.Fail {
					t.Errorf("%s: %+v fails", name, x)
				}
			}
		}
	}
}

func TestHostLinux(t *testing.T) {
	lsblk := `{"blockdevices":[{"name":"nvme0n1","type":"disk","mountpoints":[null],"children":[
		{"name":"p1","type":"part","mountpoints":["/boot"]},
		{"name":"p2","type":"part","mountpoints":[null],"children":[{"name":"root","type":"crypt","mountpoints":["/","/home"]}]}]}]}`
	env := fakeEnv(t, "linux", map[string]string{
		"lsblk --json -o NAME,TYPE,MOUNTPOINTS": lsblk, "systemctl is-active ufw": "inactive", "systemctl is-active firewalld": "inactive",
		"systemctl is-active nftables": "active", "findmnt -n -o FSTYPE --target /home": "ext4",
	}, map[string]string{"/etc/apt/apt.conf.d/20auto-upgrades": `APT::Periodic::Unattended-Upgrade "1";`})
	m := byID(preflight.Check(context.Background(), env))
	for id, want := range map[string]preflight.Status{
		"host/disk-encryption": preflight.Pass, "host/firewall": preflight.Pass, "host/home-snapshots": preflight.Warn, "host/os-updates": preflight.Pass,
	} {
		if m[id].Status != want {
			t.Errorf("%s: %s %q", id, m[id].Status, m[id].Detail)
		}
	}
	// Plain disks, no firewall, pacman: warnings; no probes at all: unknown with the command to run.
	plain := `{"blockdevices":[{"name":"sda","type":"disk","mountpoints":[null],"children":[{"name":"sda1","type":"part","mountpoints":["/"]}]}]}`
	env = fakeEnv(t, "linux", map[string]string{"lsblk --json -o NAME,TYPE,MOUNTPOINTS": plain, "systemctl": "inactive", "pacman": ""}, nil)
	m = byID(preflight.Check(context.Background(), env))
	if m["host/disk-encryption"].Status != preflight.Warn || m["host/firewall"].Status != preflight.Warn || m["host/os-updates"].Status != preflight.Warn ||
		m["host/home-snapshots"].Status != preflight.Unknown || !strings.Contains(m["host/home-snapshots"].Fix, "findmnt") {
		t.Fatalf("a bare machine: %+v", m)
	}
	// apt with unattended upgrades turned off: a warning with the command, not unknown.
	env = fakeEnv(t, "linux", nil, map[string]string{"/etc/apt/apt.conf.d/20auto-upgrades": `APT::Periodic::Unattended-Upgrade "0";`})
	if r := byID(preflight.Check(context.Background(), env))["host/os-updates"]; r.Status != preflight.Warn || r.Fix != "sudo dpkg-reconfigure -plow unattended-upgrades" {
		t.Fatalf("apt off: %+v", r)
	}
	env = fakeEnv(t, "linux", nil, nil)
	m = byID(preflight.Check(context.Background(), env))
	for _, id := range []string{"host/disk-encryption", "host/firewall", "host/home-snapshots", "host/os-updates"} {
		if m[id].Status != preflight.Unknown || m[id].Fix == "" {
			t.Errorf("%s with no probes: %+v", id, m[id])
		}
	}
	// No host check ever fails lucy: the baseline is advice.
	for _, r := range preflight.Check(context.Background(), env) {
		if r.Area == "host" && r.Status == preflight.Fail {
			t.Errorf("a host check failed: %+v", r)
		}
	}
}

func TestHostMac(t *testing.T) {
	env := fakeEnv(t, "darwin", map[string]string{
		"fdesetup status": "FileVault is On.", "/usr/libexec/ApplicationFirewall/socketfilterfw --getglobalstate": "Firewall is enabled. (State = 1)",
		"tmutil destinationinfo": "No destinations configured.", "softwareupdate --schedule": "Automatic check is off",
	}, nil)
	m := byID(preflight.Check(context.Background(), env))
	for id, want := range map[string]preflight.Status{
		"host/disk-encryption": preflight.Pass, "host/firewall": preflight.Pass, "host/home-snapshots": preflight.Warn, "host/os-updates": preflight.Warn,
	} {
		if m[id].Status != want {
			t.Errorf("%s: %s %q", id, m[id].Status, m[id].Detail)
		}
	}
}
