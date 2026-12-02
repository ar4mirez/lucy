package preflight

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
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
		{"data-dir", d.Data}, {"state-dir", d.State}, {"config-dir", d.Config}, {"runtime-dir", d.Runtime},
		{"vault-dir", d.Vault}, {"backups-dir", d.Backups},
	} {
		out = append(out, private(env, p.id, p.path, true))
	}
	out = append(out, private(env, "database", d.DB, false))
	out = append(out, private(env, "socket", d.Socket, false))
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

// private checks that one of lucy's paths, when it exists, is owned by the user and closed to group
// and others: a directory 0700 or tighter, a file or socket 0600 or tighter.
func private(env Env, id, path string, dir bool) Result {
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
	want := "0600"
	if dir {
		want = "0700"
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		r.Status, r.Detail, r.Fix = Fail, path+" is a symlink", "replace it with a real "+map[bool]string{true: "directory", false: "file"}[dir]
	case dir && !fi.IsDir():
		r.Status, r.Detail, r.Fix = Fail, path+" is not a directory", "move it aside; lucy makes the directory"
	case fi.Mode().Perm()&0o077 != 0:
		r.Status, r.Detail, r.Fix = Fail, fmt.Sprintf("%s has mode %04o", path, fi.Mode().Perm()), fmt.Sprintf("chmod %s %s (lucy preflight --repair does it)", want, path)
	default:
		if uid, ok := env.Owner(fi); ok && uid != env.Euid {
			r.Status, r.Detail, r.Fix = Fail, fmt.Sprintf("%s is owned by uid %d, not %d", path, uid, env.Euid), "it must belong to the user lucy runs as"
			return r
		}
		r.Status, r.Detail = Pass, fmt.Sprintf("%s %04o, yours", path, fi.Mode().Perm())
	}
	return r
}

func incidents(ctx context.Context, env Env) []Result {
	var out []Result
	dm := Result{Area: "incidents", ID: "daemon", Status: Unknown, Detail: "the daemon is not running", Fix: "start it with lucy daemon"}
	if _, err := env.Lstat(env.Dirs.Socket); err == nil && env.Daemon == nil {
		dm.Status, dm.Detail, dm.Fix = Fail, "a socket is at "+env.Dirs.Socket+" but no daemon answers on it: a stale socket",
			"start lucy daemon, which replaces a stale socket, or run lucy preflight --repair"
	}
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
