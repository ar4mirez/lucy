package preflight

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/remote"
)

// Daemon is what --check reads from the running daemon, over its socket, with queries only.
type Daemon interface {
	Status(ctx context.Context) (api.Status, error)
	Runs(ctx context.Context) ([]api.RunInfo, error)
	Audit(ctx context.Context) (api.AuditReport, error)
	Backups(ctx context.Context) (api.BackupList, error)
}

func invariants(ctx context.Context, env Env) []Result {
	d := env.Dirs
	var out []Result
	for _, p := range []struct{ id, path string }{
		{"data-dir", d.Data}, {"state-dir", d.State}, {"runtime-dir", d.Runtime},
		{"vault-dir", d.Vault}, {"backups-dir", d.Backups}, {"remotes-dir", d.Remotes}, {"tools-dir", d.Space}, {"bin-dir", d.Bin},
	} {
		out = append(out, private(env, p.id, p.path, true, Fail))
	}
	out = append(out, private(env, "config-dir", d.Config, true, Warn))
	out = append(out, remoteFiles(env, d.Remotes)...)
	out = append(out, private(env, "database", d.DB, false, Fail))
	out = append(out, private(env, "socket", d.Socket, false, Fail))
	rb := Result{Area: "invariants", ID: "remote-binds", Status: Pass, Detail: "the remote transport is off"}
	switch {
	case env.RemoteErr != nil:
		rb.Status, rb.Detail, rb.Fix = Fail, "config.toml does not load: "+env.RemoteErr.Error(), "fix config.toml"
	case len(env.RemoteListen) > 0:
		if _, err := remote.Binds(env.RemoteListen); err != nil {
			rb.Status, rb.Detail, rb.Fix = Fail, err.Error(), "[remote] listen takes loopback or tailnet ip:port addresses only"
		} else {
			rb.Detail = fmt.Sprintf("listens on %v, loopback or tailnet only", env.RemoteListen)
		}
	}
	out = append(out, rb)
	ar := Result{Area: "invariants", ID: "audit-chain", Status: Unknown, Detail: "the daemon is not running", Fix: "start it with lucy daemon, then check again"}
	if env.Daemon != nil {
		rep, err := env.Daemon.Audit(ctx)
		switch {
		case errors.Is(err, context.DeadlineExceeded) || api.IsCode(err, api.CodeTimeout):
			ar.Status, ar.Detail, ar.Fix = Unknown, "audit.verify timed out, so the chain was not checked: "+err.Error(),
				"run lucy audit verify when the machine is idle"
		case err != nil:
			ar.Status, ar.Detail, ar.Fix = Unknown, "audit.verify failed: "+err.Error(), ""
		case !rep.Verified:
			ar.Status, ar.Detail, ar.Fix = Fail, fmt.Sprintf("the audit chain breaks at event %d: %s", rep.BrokenAtSeq, rep.Reason),
				"see docs/runbooks/daemon.md; restore from a backup if the log was damaged"
		default:
			ar.Status, ar.Detail, ar.Fix = Pass, fmt.Sprintf("verified, %d entries", rep.Entries), ""
		}
	}
	out = append(out, ar)
	return out
}

// remoteFiles checks each paired remote's file (remotes/*.json), which holds a credential: 0600 or
// tighter and the user's, or a fail.
func remoteFiles(env Env, dir string) []Result {
	if dir == "" {
		return nil
	}
	entries, err := env.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []Result{{Area: "invariants", ID: "remote-files", Status: Unknown, Detail: err.Error(), Fix: "check by hand: ls -l " + dir}}
	}
	var out []Result
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		out = append(out, private(env, "remote:"+e.Name(), filepath.Join(dir, e.Name()), false, Fail))
	}
	return out
}

// private checks that one of lucy's paths, when it exists, is owned by the user and closed to group
// and others: a directory 0700 or tighter, a file or socket 0600 or tighter. A path open to group or
// others gets the status loose.
func private(env Env, id, path string, dir bool, loose Status) Result {
	r := Result{Area: "invariants", ID: id}
	if path == "" {
		r.Status, r.Detail = Pass, "not used"
		return r
	}
	fi, err := env.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		r.Status, r.Detail = Pass, path+" does not exist yet"
		return r
	}
	if err != nil {
		r.Status, r.Detail = Unknown, err.Error()
		return r
	}
	uid, known := env.Owner(fi)
	want := "0600"
	if dir {
		want = "0700"
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		r.Status, r.Detail, r.Fix = Fail, path+" is a symlink", "replace it with a real "+map[bool]string{true: "directory", false: "file"}[dir]
	case dir && !fi.IsDir():
		r.Status, r.Detail, r.Fix = Fail, path+" is not a directory", "move it aside; lucy makes the directory"
	case !dir && fi.IsDir():
		r.Status, r.Detail, r.Fix = Fail, path+" is a directory", "move it aside; lucy makes the file"
	case known && uid != env.Euid:
		r.Status, r.Detail, r.Fix = Fail, fmt.Sprintf("%s is owned by uid %d, not %d", path, uid, env.Euid), "it must belong to the user lucy runs as"
	case fi.Mode().Perm()&0o077 != 0 && loose == Warn:
		r.Status, r.Detail, r.Fix = Warn, fmt.Sprintf("%s has mode %04o", path, fi.Mode().Perm()), fmt.Sprintf("chmod %s %s", want[1:], path)
	case fi.Mode().Perm()&0o077 != 0:
		r.Status, r.Detail, r.Fix = Fail, fmt.Sprintf("%s has mode %04o", path, fi.Mode().Perm()), fmt.Sprintf("chmod %s %s", want, path)
		if known && (id != "runtime-dir" || !env.Dirs.Named) && (id != "socket" || !staleSocket(env)) {
			r.Fix += " (lucy preflight --repair does it)"
		}
	default:
		r.Status, r.Detail = Pass, fmt.Sprintf("%s %04o, yours", path, fi.Mode().Perm())
	}
	return r
}

func incidents(ctx context.Context, env Env) []Result {
	var out []Result
	dm := Result{Area: "incidents", ID: "daemon", Status: Unknown, Detail: "the daemon is not running", Fix: "start it with lucy daemon"}
	if _, err := env.Lstat(env.Dirs.Socket); err == nil && env.Daemon == nil {
		if errors.Is(env.DaemonErr, client.ErrNotRunning) {
			dm.Status, dm.Detail, dm.Fix = Fail, "a socket is at "+env.Dirs.Socket+" but no daemon answers on it: a stale socket",
				"start lucy daemon, which replaces a stale socket, or run lucy preflight --repair"
			if !socketDirReady(env) {
				dm.Fix = "make " + env.Dirs.Runtime + " a private directory first (yours, 0700), then start lucy daemon, which replaces a stale socket"
			}
		} else if env.DaemonErr != nil {
			dm.Detail, dm.Fix = "status.get on "+env.Dirs.Socket+" failed: "+env.DaemonErr.Error(), "check the daemon's log, then check again"
		}
	}
	out = append(out, daemonLock(env))
	if env.Daemon == nil {
		return append(out, dm,
			Result{Area: "incidents", ID: "duplicate-runs", Status: Unknown, Detail: "the daemon is not running"},
			Result{Area: "incidents", ID: "expired-leases", Status: Unknown, Detail: "the daemon is not running"},
			Result{Area: "incidents", ID: "backups", Status: Unknown, Detail: "the daemon is not running"})
	}
	if st, err := env.Daemon.Status(ctx); err == nil {
		dm.Status, dm.Detail, dm.Fix = Pass, fmt.Sprintf("lucy %s, pid %d, up %s", st.ServerVersion, st.PID, time.Duration(st.UptimeSeconds)*time.Second), ""
	} else {
		dm.Status, dm.Detail = Unknown, "status.get failed: "+err.Error()
	}
	out = append(out, dm)
	runs, err := env.Daemon.Runs(ctx)
	dup := Result{Area: "incidents", ID: "duplicate-runs", Status: Pass, Detail: "no flight has two live runs"}
	exp := Result{Area: "incidents", ID: "expired-leases", Status: Pass, Detail: "no lease is past its expiry"}
	if err != nil {
		dup.Status, dup.Detail = Unknown, "runs.list failed: "+err.Error()
		exp.Status, exp.Detail = Unknown, dup.Detail
	} else {
		live := map[string][]string{}
		now := env.Now()
		var expired []string
		for _, r := range runs {
			if r.State != "queued" && r.State != "leased" {
				continue
			}
			key := r.Org + "/" + r.Flight
			live[key] = append(live[key], r.Run)
			// The daemon expires leases every few seconds; one past its expiry by a minute was missed.
			if r.State == "leased" && !r.ExpiresAt.IsZero() && now.Sub(r.ExpiresAt) > time.Minute {
				expired = append(expired, r.Org+"/"+r.Run)
			}
		}
		for flight, rs := range live {
			if len(rs) > 1 {
				dup.Status, dup.Detail, dup.Fix = Fail, fmt.Sprintf("flight %s has %d live runs: %v", flight, len(rs), rs),
					"a flight never has two live runs; report it with lucy events --run for each"
				break
			}
		}
		if len(expired) > 0 {
			exp.Status, exp.Detail, exp.Fix = Warn, fmt.Sprintf("%d leases are past their expiry and not yet expired: %v", len(expired), expired),
				"check the daemon's log; restarting it expires them"
		}
	}
	out = append(out, dup, exp)
	bk := Result{Area: "incidents", ID: "backups", Status: Warn, Detail: "no backup yet", Fix: "take one with lucy backup"}
	if list, err := env.Daemon.Backups(ctx); err != nil {
		bk.Status, bk.Detail, bk.Fix = Unknown, "backup.list failed: "+err.Error(), ""
	} else if len(list.Backups) > 0 {
		age := env.Now().Sub(list.Backups[0].At)
		if age > 26*time.Hour {
			bk.Detail = fmt.Sprintf("the newest backup is %s old", age.Round(time.Hour))
		} else {
			bk.Status, bk.Detail, bk.Fix = Pass, fmt.Sprintf("the newest backup is %s old", age.Round(time.Minute)), ""
		}
	}
	return append(out, bk)
}

// daemonLock checks the daemon's lock (lucy.lock in the runtime directory) without taking it. On
// Linux it reads /proc/locks for a flock on the lock file's inode and checks its holder is alive; a
// live holder with no daemon answering is a daemon that cannot be reached and blocks a new one.
func daemonLock(env Env) Result {
	r := Result{Area: "incidents", ID: "daemon-lock"}
	lock := env.Dirs.Lock
	if env.GOOS != "linux" {
		if env.Daemon != nil {
			r.Status, r.Detail = Pass, "the daemon answers"
		} else {
			r.Status, r.Detail, r.Fix = Unknown, "the daemon is not running", "check by hand: lsof "+lock
		}
		return r
	}
	pid, err := lockHolder(env, lock)
	switch {
	case err != nil:
		r.Status, r.Detail, r.Fix = Unknown, err.Error(), "check by hand: cat /proc/locks; lsof "+lock
	case pid != 0 && env.Daemon != nil:
		r.Status, r.Detail = Pass, fmt.Sprintf("pid %d holds %s and the daemon answers", pid, lock)
	case pid != 0 && errors.Is(env.DaemonErr, client.ErrNotRunning):
		r.Status, r.Detail, r.Fix = Fail, fmt.Sprintf("a daemon (pid %d) holds the lock but does not answer on %s", pid, env.Dirs.Socket),
			"stop it, then start lucy daemon"
	case pid != 0:
		r.Status, r.Detail, r.Fix = Unknown, fmt.Sprintf("pid %d holds %s, but status.get on %s failed: %v", pid, lock, env.Dirs.Socket, env.DaemonErr),
			"check the daemon's log, then check again"
	case env.Daemon != nil:
		r.Status, r.Detail = Pass, "the daemon answers"
	default:
		r.Status, r.Detail, r.Fix = Unknown, "no live process holds "+lock+": the daemon is not running", "start it with lucy daemon"
	}
	return r
}

// lockHolder returns the pid of the live process holding a flock on path, or 0 when none does.
func lockHolder(env Env, path string) (int, error) {
	if path == "" {
		return 0, nil
	}
	fi, err := env.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("cannot read " + path + "'s inode")
	}
	dev := uint64(st.Dev) // #nosec G115 -- a device number, int32 on macOS
	want := fmt.Sprintf("%02x:%02x:%d", unix.Major(dev), unix.Minor(dev), st.Ino)
	locks, err := env.ReadFile("/proc/locks")
	if err != nil {
		return 0, fmt.Errorf("cannot read /proc/locks: %w", err)
	}
	// A line is "1: FLOCK  ADVISORY  WRITE 1234 fd:01:5678 0 EOF"; a waiter's has "->" after the number.
	for _, line := range strings.Split(string(locks), "\n") {
		f := strings.Fields(line)
		if len(f) < 6 || f[1] != "FLOCK" || f[5] != want {
			continue
		}
		pid, err := strconv.Atoi(f[4])
		if err != nil || pid <= 0 {
			continue
		}
		if _, err := env.Lstat("/proc/" + f[4]); err == nil {
			return pid, nil
		}
	}
	return 0, nil
}
