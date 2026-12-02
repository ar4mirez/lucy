package preflight_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/preflight"
)

// The oracle is LUCY-OPS-002 as planned: --repair repairs only what lucy owns (file modes, pinned
// tools, a stale socket through the path guard), plan first; it never touches a path that is not
// the user's, a symlink, the root or the home directory.

func shortDir(t *testing.T) string {
	t.Helper()
	if d := t.TempDir(); len(d) < 60 {
		return d
	}
	d, err := os.MkdirTemp("", "lr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func mkMode(t *testing.T, p string, mode os.FileMode, dir bool) string {
	t.Helper()
	var err error
	if dir {
		err = os.MkdirAll(p, 0o700)
	} else {
		err = os.WriteFile(p, nil, 0o600)
	}
	if err == nil {
		err = os.Chmod(p, mode)
	}
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func repairEnv(t *testing.T) (preflight.Env, string) {
	root := shortDir(t)
	env := fakeEnv(t, "linux", nil, nil)
	run := mkMode(t, filepath.Join(root, "run"), 0o700, true)
	env.Dirs = preflight.Dirs{
		Data: mkMode(t, filepath.Join(root, "data"), 0o755, true), State: mkMode(t, filepath.Join(root, "state"), 0o700, true),
		Config: mkMode(t, filepath.Join(root, "config"), 0o775, true), Remotes: mkMode(t, filepath.Join(root, "config", "remotes"), 0o700, true),
		Runtime: run, Socket: filepath.Join(run, "lucy.sock"),
	}
	env.Dirs.DB = mkMode(t, filepath.Join(env.Dirs.Data, "lucy.db"), 0o644, false)
	mkMode(t, filepath.Join(env.Dirs.Remotes, "phone.json"), 0o640, false)
	mkMode(t, filepath.Join(env.Dirs.Remotes, "notes.txt"), 0o644, false) // not a remote: left alone
	if err := os.Symlink(env.Dirs.State, filepath.Join(root, "vault")); err != nil {
		t.Fatal(err)
	}
	env.Dirs.Vault = filepath.Join(root, "vault") // a symlink: never repaired
	ln, err := net.Listen("unix", env.Dirs.Socket)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	env.DaemonErr = client.ErrNotRunning
	return env, root
}

func TestPlanRepair(t *testing.T) {
	env, _ := repairEnv(t)
	berth, claude := preflight.Manifest[0], preflight.Manifest[1]
	steps := []preflight.Step{{Tool: berth, Action: "link"}, {Tool: claude, Action: "present"}}
	got := map[string]preflight.Repair{}
	for _, r := range preflight.PlanRepair(env, steps) {
		got[r.Check] = r
	}
	want := map[string]string{
		"invariants/data-dir": "chmod 0700 (was 0755)", "invariants/config-dir": "chmod 0700 (was 0775)", "invariants/database": "chmod 0600 (was 0644)",
		"invariants/remote:phone.json": "chmod 0600 (was 0640)", "incidents/daemon": "remove the stale socket, holding the daemon's lock",
		"inventory/berth": "relink berth's programs in lucy's bin directory",
	}
	for check, action := range want {
		if got[check].Action != action {
			t.Errorf("%s: %q, want %q", check, got[check].Action, action)
		}
	}
	if len(got) != len(want) {
		t.Errorf("unexpected repairs: %+v", got)
	}
	// A daemon that answers slowly or refuses is not a stale socket.
	env.DaemonErr = context.DeadlineExceeded
	for _, r := range preflight.PlanRepair(env, nil) {
		if r.Kind == "socket" {
			t.Fatalf("a busy daemon's socket planned for removal: %+v", r)
		}
	}
}

func TestApplyRepairs(t *testing.T) {
	env, root := repairEnv(t)
	rs := preflight.PlanRepair(env, nil)
	var cleared []string
	clear := func(p string) error { cleared = append(cleared, p); return os.Remove(p) }
	log := filepath.Join(root, "state", "preflight.log")
	if err := preflight.ApplyRepairs(context.Background(), env, preflight.Mise{}, rs, nil, clear, root, log, time.Now); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]os.FileMode{env.Dirs.Data: 0o700, env.Dirs.Config: 0o700, env.Dirs.DB: 0o600,
		filepath.Join(env.Dirs.Remotes, "phone.json"): 0o600, filepath.Join(env.Dirs.Remotes, "notes.txt"): 0o644} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %04o", p, fi, err, want)
		}
	}
	if len(cleared) != 1 || cleared[0] != env.Dirs.Socket {
		t.Errorf("cleared %v", cleared)
	}
	raw, _ := os.ReadFile(log)
	if n := strings.Count(string(raw), `"result":"repaired"`); n != len(rs) {
		t.Errorf("log has %d repaired of %d: %s", n, len(rs), raw)
	}
	// Checked again: the repaired invariants pass.
	m := byID(preflight.Check(context.Background(), env))
	for _, id := range []string{"invariants/data-dir", "invariants/config-dir", "invariants/database", "invariants/remote:phone.json"} {
		if m[id].Status != preflight.Pass {
			t.Errorf("%s after repair: %+v", id, m[id])
		}
	}
}

func TestApplyRepairsGuardsTheSocket(t *testing.T) {
	env, root := repairEnv(t)
	called := false
	clear := func(string) error { called = true; return nil }
	for _, p := range []string{"/", root, filepath.Join(root, "elsewhere.sock"), "relative.sock"} {
		r := preflight.Repair{Check: "incidents/daemon", Kind: "socket", Path: p, Action: "remove"}
		err := preflight.ApplyRepairs(context.Background(), env, preflight.Mise{}, []preflight.Repair{r}, nil, clear, root, filepath.Join(root, "log"), time.Now)
		if err == nil || called {
			t.Errorf("%s: %v, cleared %v", p, err, called)
		}
	}
	for _, p := range []string{"/", root} {
		r := preflight.Repair{Check: "invariants/x", Kind: "chmod", Path: p, Mode: 0o700, Action: "chmod"}
		if err := preflight.ApplyRepairs(context.Background(), env, preflight.Mise{}, []preflight.Repair{r}, nil, clear, root, filepath.Join(root, "log"), time.Now); err == nil {
			t.Errorf("chmod %s was not refused", p)
		}
	}
	if err := preflight.SocketGuard(env.Dirs.Socket, env.Dirs.Runtime, root); err != nil {
		t.Errorf("lucy's own socket: %v", err)
	}
	// A failed clear is reported and recorded.
	fail := func(string) error { return errors.New("held") }
	r := preflight.Repair{Check: "incidents/daemon", Kind: "socket", Path: env.Dirs.Socket, Action: "remove"}
	log := filepath.Join(root, "log2")
	if err := preflight.ApplyRepairs(context.Background(), env, preflight.Mise{}, []preflight.Repair{r}, nil, fail, root, log, time.Now); err == nil {
		t.Fatal("a failed clear passed")
	}
	if raw, _ := os.ReadFile(log); !strings.Contains(string(raw), `"result":"failed: held"`) {
		t.Errorf("log: %s", raw)
	}
}

// When the second of two tool installs fails, the log records the first repaired, the second
// failed, and nothing else.
func TestApplyRepairsRecordsTheFailedTool(t *testing.T) {
	berth, claude := preflight.Manifest[0], preflight.Manifest[1]
	recordsTheFailedTool(t, []preflight.Step{{Tool: berth, Action: "install"}, {Tool: claude, Action: "install"}},
		[]string{"inventory/berth repaired", "inventory/claude-code failed"})
	// A link planned before the install that fails never ran: it is not recorded at all.
	recordsTheFailedTool(t, []preflight.Step{{Tool: berth, Action: "link"}, {Tool: claude, Action: "install"}},
		[]string{"inventory/claude-code failed"})
}

func recordsTheFailedTool(t *testing.T, plan []preflight.Step, want []string) {
	t.Helper()
	data := t.TempDir()
	f := &fakeMise{t: t, installed: map[string][]string{}, fail: "claude@" + claudecode.Pinned}
	m := preflight.Mise{Space: preflight.SpaceIn(data), Run: f.run, Path: "/usr/bin", Home: data}
	env := fakeEnv(t, "linux", nil, nil)
	rs := preflight.PlanRepair(env, plan)
	log := filepath.Join(data, "preflight.log")
	if err := preflight.ApplyRepairs(context.Background(), env, m, rs, plan, nil, data, log, time.Now); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("apply: %v", err)
	}
	raw, _ := os.ReadFile(log)
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var rec preflight.Repaired
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Check != "" {
			got = append(got, rec.Check+" "+strings.SplitN(rec.Result, ":", 2)[0])
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("recorded %v, want %v\n%s", got, want, raw)
	}
}

// A loose path that is not the user's is not repaired, and its fix says so instead of naming --repair.
func TestNotYoursIsLeftWithItsOwnFix(t *testing.T) {
	env, _ := repairEnv(t)
	env.Euid++ // every path now belongs to someone else
	for _, r := range preflight.PlanRepair(env, nil) {
		if r.Kind == "chmod" {
			t.Errorf("planned a chmod of a path that is not yours: %+v", r)
		}
	}
	m := byID(preflight.Check(context.Background(), env))
	for _, id := range []string{"invariants/data-dir", "invariants/database", "invariants/config-dir", "invariants/remote:phone.json"} {
		r := m[id]
		if r.Status != preflight.Fail || r.Fix != "it must belong to the user lucy runs as" || !strings.Contains(r.Detail, "is owned by uid") {
			t.Errorf("%s: %+v", id, r)
		}
	}
}

// A file-expected path that is a directory is the owner's to move aside: not repaired, and its fix
// does not name --repair.
func TestWrongKindIsLeftWithItsOwnFix(t *testing.T) {
	env, _ := repairEnv(t)
	if err := os.Remove(env.Dirs.DB); err != nil {
		t.Fatal(err)
	}
	mkMode(t, env.Dirs.DB, 0o755, true)
	for _, r := range preflight.PlanRepair(env, nil) {
		if r.Check == "invariants/database" {
			t.Errorf("planned a repair of a directory where the database belongs: %+v", r)
		}
	}
	r := byID(preflight.Check(context.Background(), env))["invariants/database"]
	if r.Status != preflight.Fail || r.Fix != "move it aside; lucy makes the file" {
		t.Errorf("database as a directory: %+v", r)
	}
}

// A stale socket in a directory that is not private, and that --repair does not make private, is
// not planned for removal: the removal would be refused.
func TestStaleSocketInALooseNamedDirectoryIsLeft(t *testing.T) {
	env, _ := repairEnv(t)
	if err := os.Chmod(env.Dirs.Runtime, 0o755); err != nil {
		t.Fatal(err)
	}
	env.Dirs.Named = true
	for _, r := range preflight.PlanRepair(env, nil) {
		if r.Check == "incidents/daemon" || r.Check == "invariants/runtime-dir" {
			t.Errorf("planned %+v", r)
		}
	}
	env.Dirs.Named = false // lucy's own runtime directory: chmodded first, then the socket removed
	got := map[string]bool{}
	for _, r := range preflight.PlanRepair(env, nil) {
		got[r.Check] = true
	}
	if !got["invariants/runtime-dir"] || !got["incidents/daemon"] {
		t.Errorf("lucy's own loose runtime directory: %v", got)
	}
}
