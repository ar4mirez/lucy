package preflight

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ar4mirez/lucy/internal/api/client"
)

// Repair is one change lucy preflight --repair makes, only ever to what lucy owns (LUCY-OPS-002):
// a mode on one of lucy's own paths, a stale socket, or a pinned tool in lucy's space.
type Repair struct {
	Check  string      `json:"check"`  // the check it repairs, area/id
	Action string      `json:"action"` // what it does, in lucy's words
	Path   string      `json:"path,omitempty"`
	Mode   os.FileMode `json:"-"`    // chmod: the new mode
	Kind   string      `json:"kind"` // chmod, socket or tool
	Step   *Step       `json:"-"`    // tool: the install plan's step
}

// privatePath is one of lucy's paths that must be closed to group and others.
type privatePath struct {
	id, path string
	dir      bool
}

func privatePaths(env Env) []privatePath {
	d := env.Dirs
	runtime := d.Runtime
	if d.Named {
		runtime = ""
	}
	ps := []privatePath{
		{"data-dir", d.Data, true}, {"state-dir", d.State, true}, {"runtime-dir", runtime, true}, {"vault-dir", d.Vault, true},
		{"backups-dir", d.Backups, true}, {"remotes-dir", d.Remotes, true}, {"tools-dir", d.Space, true}, {"bin-dir", d.Bin, true},
		{"config-dir", d.Config, true}, {"database", d.DB, false}, {"socket", d.Socket, false},
	}
	if d.Remotes != "" && env.ReadDir != nil {
		if entries, err := env.ReadDir(d.Remotes); err == nil {
			for _, e := range entries {
				if filepath.Ext(e.Name()) == ".json" {
					ps = append(ps, privatePath{"remote:" + e.Name(), filepath.Join(d.Remotes, e.Name()), false})
				}
			}
		}
	}
	return ps
}

// PlanRepair lists what lucy can repair on this machine; it changes nothing. A mode is repaired
// only on a path that is the user's, not a symlink, and of the right kind, by taking away group
// and other bits; a socket only when no daemon answers on it (the dial is refused) and its directory
// is, or is being made, private; a tool only as
// the install plan's install or link step. Everything else is left to the owner.
func PlanRepair(env Env, tools []Step) []Repair {
	var out []Repair
	stale := staleSocket(env)
	for _, p := range privatePaths(env) {
		if p.path == "" || (p.id == "socket" && stale) { // a stale socket is removed, not chmodded
			continue
		}
		fi, err := env.Lstat(p.path)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.Mode().Perm()&0o077 == 0 {
			continue
		}
		if p.dir != fi.IsDir() {
			continue
		}
		if uid, ok := env.Owner(fi); !ok || uid != env.Euid {
			continue
		}
		mode := fi.Mode().Perm() & 0o600
		if p.dir {
			mode = fi.Mode().Perm() & 0o700
		}
		out = append(out, Repair{Check: "invariants/" + p.id, Kind: "chmod", Path: p.path, Mode: mode,
			Action: fmt.Sprintf("chmod %04o (was %04o)", mode, fi.Mode().Perm())})
	}
	if stale && socketDirReady(env) {
		out = append(out, Repair{Check: "incidents/daemon", Kind: "socket", Path: env.Dirs.Socket, Action: "remove the stale socket, holding the daemon's lock"})
	}
	for i := range tools {
		s := &tools[i]
		switch s.Action {
		case "install":
			out = append(out, Repair{Check: "inventory/" + s.Tool.Name, Kind: "tool", Step: s, Action: "install " + s.Tool.Name + " " + s.Tool.Version + " in lucy's space"})
		case "link":
			out = append(out, Repair{Check: "inventory/" + s.Tool.Name, Kind: "tool", Step: s, Action: "relink " + s.Tool.Name + "'s programs in lucy's bin directory"})
		}
	}
	return out
}

// staleSocket reports whether a socket is at lucy's socket path with no daemon answering on it:
// the dial was refused.
func staleSocket(env Env) bool {
	s := env.Dirs.Socket
	if s == "" || env.Daemon != nil || !errors.Is(env.DaemonErr, client.ErrNotRunning) {
		return false
	}
	fi, err := env.Lstat(s)
	return err == nil && fi.Mode()&os.ModeSocket != 0
}

// socketDirReady reports whether a stale socket's directory is private by the time --repair removes
// the socket: a real directory, the user's, and closed to group and others, or made so by a chmod
// --repair plans (never for a directory named with --socket). Otherwise the removal would be refused.
func socketDirReady(env Env) bool {
	fi, err := env.Lstat(env.Dirs.Runtime)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return false
	}
	if uid, ok := env.Owner(fi); !ok || uid != env.Euid {
		return false
	}
	return fi.Mode().Perm()&0o077 == 0 || !env.Dirs.Named
}

// SocketGuard refuses a socket path lucy must never remove: the root, the home directory, or
// anything not directly inside lucy's runtime directory.
func SocketGuard(sock, runtimeDir, home string) error {
	c := filepath.Clean(sock)
	switch {
	case !filepath.IsAbs(c) || c == "/" || (home != "" && c == filepath.Clean(home)):
		return fmt.Errorf("refusing to remove %s", sock)
	case runtimeDir == "" || filepath.Dir(c) != filepath.Clean(runtimeDir):
		return fmt.Errorf("refusing to remove %s: not in lucy's runtime directory %s", sock, runtimeDir)
	}
	return nil
}

// Repaired records one repair in lucy's preflight log.
type Repaired struct {
	At     time.Time `json:"at"`
	Check  string    `json:"check"`
	Action string    `json:"action"`
	Path   string    `json:"path,omitempty"`
	Result string    `json:"result"` // "repaired", or why not
}

// ApplyRepairs makes the repairs: modes first, then the stale socket (through clearSocket, after
// SocketGuard), then the tools (through Apply, with plan, the whole install plan). Each outcome is
// appended to log; the first failure stops it. When Apply fails at one tool's step, the tool
// repairs whose step Apply finished are recorded repaired, then that one failed; the others,
// which did not run, are not recorded.
func ApplyRepairs(ctx context.Context, env Env, m Mise, rs []Repair, plan []Step, clearSocket func(string) error, home, log string, now func() time.Time) error {
	record := func(r Repair, err error) error {
		res := "repaired"
		if err != nil {
			res = "failed: " + err.Error()
		}
		if lerr := appendJSON(log, Repaired{At: now().UTC(), Check: r.Check, Action: r.Action, Path: r.Path, Result: res}); lerr != nil {
			return lerr
		}
		if err != nil {
			return fmt.Errorf("%s: %s: %w", r.Check, r.Action, err)
		}
		return nil
	}
	tools := false
	for _, r := range rs {
		var err error
		switch r.Kind {
		case "chmod":
			err = chmodOwn(env, r.Path, home, r.Mode)
		case "socket":
			if err = SocketGuard(r.Path, env.Dirs.Runtime, home); err == nil {
				err = clearSocket(r.Path)
			}
		case "tool":
			tools = true
			continue
		}
		if err := record(r, err); err != nil {
			return err
		}
	}
	if !tools {
		return nil
	}
	err := Apply(ctx, m, plan, log, now)
	var se *StepError
	failed, done := "", map[string]bool{}
	if errors.As(err, &se) {
		failed = se.Tool
		for _, n := range se.Done {
			done[n] = true
		}
	}
	var failing *Repair
	for i, r := range rs {
		if r.Kind != "tool" {
			continue
		}
		switch name := r.Step.Tool.Name; {
		case err != nil && failing == nil && (failed == "" || name == failed):
			failing = &rs[i]
		case err == nil || done[name]:
			if lerr := record(r, nil); lerr != nil {
				return lerr
			}
		}
	}
	if failing != nil {
		return record(*failing, err)
	}
	return err
}

// chmodOwn changes a mode only on what PlanRepair saw: still the user's, not a symlink.
func chmodOwn(env Env, path, home string, mode os.FileMode) error {
	if c := filepath.Clean(path); !filepath.IsAbs(c) || c == "/" || (home != "" && c == filepath.Clean(home)) {
		return fmt.Errorf("refusing to change %s", path)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("it became a symlink; left alone")
	}
	if uid, ok := env.Owner(fi); !ok || uid != env.Euid {
		return errors.New("it is no longer yours; left alone")
	}
	return os.Chmod(path, mode)
}
