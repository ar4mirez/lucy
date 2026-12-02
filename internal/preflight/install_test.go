package preflight_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/preflight"
)

// The oracle is LUCY-OPS-001 as planned: lucy preflight plans first, then installs every tool of
// its embedded, pinned manifest through mise in lucy's own space, and never changes the user's
// mise config or shell files; berth is pinned; optional tools come only when asked for.

func names(ts []preflight.Tool) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}

func TestSelect(t *testing.T) {
	ts, err := preflight.Select([]string{""})
	if err != nil || !slices.Equal(names(ts), []string{"berth", "claude-code"}) {
		t.Fatalf("required only: %v %v", names(ts), err)
	}
	// An axi tool brings node, installed first.
	ts, err = preflight.Select([]string{"lavish-axi"})
	if err != nil || !slices.Equal(names(ts), []string{"berth", "claude-code", "node", "lavish-axi"}) {
		t.Fatalf("with lavish-axi: %v %v", names(ts), err)
	}
	for _, bad := range []string{"nope", "berth", "../x"} {
		if _, err := preflight.Select([]string{bad}); !errors.Is(err, preflight.ErrUnknownTool) {
			t.Errorf("--with %q: %v", bad, err)
		}
	}
	// Every pin is exact, and Claude Code's is the adapter's.
	for _, tool := range preflight.Manifest {
		if strings.ContainsAny(tool.Version, "^~*<>= ") || tool.Version == "" || tool.Version == "latest" || len(tool.Bins) == 0 {
			t.Errorf("%s: not an exact pin with programs: %+v", tool.Name, tool)
		}
	}
	if i := slices.IndexFunc(preflight.Manifest, func(t preflight.Tool) bool { return t.Name == "claude-code" }); preflight.Manifest[i].Version != claudecode.Pinned {
		t.Errorf("claude-code pinned to %s, the adapter runs %s", preflight.Manifest[i].Version, claudecode.Pinned)
	}
}

func TestSpaceEnvStaysInTheSpace(t *testing.T) {
	sp := preflight.SpaceIn("/d/lucy")
	env := sp.Env("/usr/bin", "/home/u")
	got := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	// mise's documented locations: data, cache, state, config dir, global and system config files.
	for _, k := range []string{"MISE_DATA_DIR", "MISE_CACHE_DIR", "MISE_STATE_DIR", "MISE_CONFIG_DIR", "MISE_GLOBAL_CONFIG_FILE", "MISE_SYSTEM_CONFIG_FILE"} {
		if !strings.HasPrefix(got[k], "/d/lucy/mise/") {
			t.Errorf("%s=%q is outside lucy's space", k, got[k])
		}
	}
	if got["MISE_CEILING_PATHS"] != "/d/lucy/mise" || got["HOME"] != "/home/u" || !strings.HasSuffix(got["PATH"], ":/usr/bin") {
		t.Errorf("env: %v", got)
	}
	if len(env) != len(got) || len(env) != 12 {
		t.Errorf("unexpected variables: %v", env)
	}
}

// fakeMise is mise, as lucy's space sees it: what is installed, each call, and its environment.
type fakeMise struct {
	t         *testing.T
	installed map[string][]string
	calls     []string
	fail      string // an install that fails
}

func (f *fakeMise) run(_ context.Context, env []string, dir string, args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	if !slices.Contains(env, "MISE_CEILING_PATHS="+dir) {
		f.t.Errorf("mise ran from %s without the space's environment: %v", dir, env)
	}
	switch args[0] {
	case "ls":
		b, _ := json.Marshal(func() map[string][]map[string]string {
			out := map[string][]map[string]string{}
			for k, vs := range f.installed {
				for _, v := range vs {
					out[k] = append(out[k], map[string]string{"version": v})
				}
			}
			return out
		}())
		return string(b), nil
	case "install":
		if args[1] == f.fail {
			return "downloading\nmise ERROR checksum mismatch", errors.New("exit status 1")
		}
		k, v, _ := strings.Cut(args[1], "@")
		f.installed[k] = append(f.installed[k], v)
		return "", nil
	case "which":
		if len(args) != 4 || args[1] != "--tool" || !strings.Contains(args[2], "@") {
			f.t.Errorf("mise which without the pinned tool: %v", args)
		}
		return filepath.Join(dir, "data", "installs", args[3]) + "\n", nil
	}
	return "", errors.New("unexpected")
}

func TestPlanAndApply(t *testing.T) {
	data := t.TempDir()
	f := &fakeMise{t: t, installed: map[string][]string{}}
	m := preflight.Mise{Space: preflight.SpaceIn(data), Run: f.run, Path: "/usr/bin", Home: data}
	tools, _ := preflight.Select([]string{"gh-axi"})
	// No space yet: everything to install, and mise is not even asked.
	plan, err := preflight.Plan(context.Background(), m, tools)
	if err != nil || len(f.calls) != 0 {
		t.Fatalf("plan: %v %v", err, f.calls)
	}
	for _, s := range plan {
		if s.Action != "install" {
			t.Fatalf("plan with no space: %+v", plan)
		}
	}
	log := filepath.Join(data, "state", "preflight.log")
	if err := preflight.Apply(context.Background(), m, plan, log, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	// In manifest order, node before the npm tool that needs it, each at its pin.
	var installs []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "install ") {
			installs = append(installs, strings.TrimPrefix(c, "install "))
		}
	}
	want := []string{"github:ar4mirez/berth@0.13.0", "claude@" + claudecode.Pinned, "node@26.13.1", "npm:gh-axi@0.1.52"}
	if !slices.Equal(installs, want) {
		t.Fatalf("installs %v, want %v", installs, want)
	}
	cfg, err := os.ReadFile(m.Space.ConfigFile())
	if err != nil || !strings.Contains(string(cfg), `"github:ar4mirez/berth" = "0.13.0"`) || !strings.Contains(string(cfg), `"npm:gh-axi" = "0.1.52"`) {
		t.Fatalf("lucy's mise config: %s %v", cfg, err)
	}
	for p, want := range map[string]os.FileMode{m.Space.Home: 0o700, m.Space.Bin: 0o700, m.Space.ConfigFile(): 0o600, log: 0o600} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %o", p, fi, err, want)
		}
	}
	for _, bin := range []string{"berth", "claude", "node", "npm", "npx", "gh-axi"} {
		if target, err := os.Readlink(filepath.Join(m.Space.Bin, bin)); err != nil || target != filepath.Join(m.Space.Home, "data", "installs", bin) {
			t.Errorf("bin/%s -> %q %v", bin, target, err)
		}
	}
	raw, _ := os.ReadFile(log)
	if n := strings.Count(string(raw), `"result":"installed"`); n != 4 {
		t.Errorf("log: %s", raw)
	}
	// Planned again: every tool present, nothing to do.
	plan, err = preflight.Plan(context.Background(), m, tools)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range plan {
		if s.Action != "present" {
			t.Errorf("second plan: %+v", s)
		}
	}
	// A deleted link, or one to another program, plans "link", and Apply relinks only that tool.
	node := filepath.Join(m.Space.Bin, "node")
	for _, breakLink := range []func() error{
		func() error { return os.Remove(node) },
		func() error { _ = os.Remove(node); return os.Symlink("/elsewhere/node", node) },
	} {
		if err := breakLink(); err != nil {
			t.Fatal(err)
		}
		relink(t, m, tools, f, log)
	}
	// A regular file in bin plans "link" and is refused, never removed; moved away, it is relinked.
	if err := os.Remove(node); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(node, []byte("mine"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, err = preflight.Plan(context.Background(), m, tools)
	if err != nil || plan[2].Action != "link" {
		t.Fatalf("plan with a file in bin: %+v %v", plan, err)
	}
	if err := preflight.Apply(context.Background(), m, plan, log, time.Now); err == nil || !strings.Contains(err.Error(), "not a link lucy made") {
		t.Fatalf("a file in bin: %v", err)
	}
	if b, _ := os.ReadFile(node); string(b) != "mine" {
		t.Fatal("the file in bin was changed")
	}
	if err := os.Rename(node, filepath.Join(data, "node.mine")); err != nil {
		t.Fatal(err)
	}
	relink(t, m, tools, f, log)
}

// relink plans with bin/node broken, expects only node to need linking, and applies the plan.
func relink(t *testing.T, m preflight.Mise, tools []preflight.Tool, f *fakeMise, log string) {
	t.Helper()
	plan, err := preflight.Plan(context.Background(), m, tools)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range plan {
		if want := map[bool]string{true: "link", false: "present"}[s.Tool.Name == "node"]; s.Action != want {
			t.Fatalf("plan: %s %s, want %s", s.Tool.Name, s.Action, want)
		}
	}
	f.calls = nil
	if err := preflight.Apply(context.Background(), m, plan, log, time.Now); err != nil {
		t.Fatalf("relinking: %v", err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "install ") || (strings.HasPrefix(c, "which ") && !strings.Contains(c, "node@")) {
			t.Errorf("relinking node ran %q", c)
		}
	}
	node := filepath.Join(m.Space.Bin, "node")
	if target, err := os.Readlink(node); err != nil || target != filepath.Join(m.Space.Home, "data", "installs", "node") {
		t.Fatalf("bin/node -> %q %v", target, err)
	}
}

func TestApplyStopsAtTheFirstFailure(t *testing.T) {
	data := t.TempDir()
	f := &fakeMise{t: t, installed: map[string][]string{}, fail: "claude@" + claudecode.Pinned}
	m := preflight.Mise{Space: preflight.SpaceIn(data), Run: f.run, Path: "/usr/bin", Home: data}
	tools, _ := preflight.Select(nil)
	plan, _ := preflight.Plan(context.Background(), m, tools)
	log := filepath.Join(data, "preflight.log")
	err := preflight.Apply(context.Background(), m, plan, log, time.Now)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("apply: %v", err)
	}
	raw, _ := os.ReadFile(log)
	if !strings.Contains(string(raw), `"tool":"berth","mise":"github:ar4mirez/berth","version":"0.13.0","result":"installed"`) ||
		!strings.Contains(string(raw), `"tool":"claude-code"`) || !strings.Contains(string(raw), "failed: exit status 1: mise ERROR checksum mismatch") {
		t.Errorf("log: %s", raw)
	}
	if entries, _ := os.ReadDir(m.Space.Bin); len(entries) != 0 {
		t.Errorf("linked after a failure: %v", entries)
	}
}

func TestBerthCheck(t *testing.T) {
	bin := t.TempDir()
	if err := os.Symlink("/lucy/data/mise/installs/berth", filepath.Join(bin, "berth")); err != nil {
		t.Fatal(err)
	}
	space := func(m map[string][]string, err error) func(context.Context) (map[string][]string, error) {
		return func(context.Context) (map[string][]string, error) { return m, err }
	}
	for _, c := range []struct {
		name  string
		path  map[string]string
		tools func(context.Context) (map[string][]string, error)
		want  preflight.Status
	}{
		{"pinned in the space and linked", nil, space(map[string][]string{"github:ar4mirez/berth": {"0.12.5", "0.13.0"}}, nil), preflight.Pass},
		{"another version in the space, none on PATH", nil, space(map[string][]string{"github:ar4mirez/berth": {"0.12.5"}}, nil), preflight.Fail},
		{"on PATH only", map[string]string{"berth": ""}, space(map[string][]string{}, nil), preflight.Warn},
		{"no mise to ask, on PATH", map[string]string{"berth": ""}, nil, preflight.Warn},
		{"the space does not answer", nil, space(nil, errors.New("mise broke")), preflight.Unknown},
		{"nowhere", nil, nil, preflight.Fail},
	} {
		env := fakeEnv(t, "linux", c.path, nil)
		env.Tools = c.tools
		env.Dirs.Bin = bin
		r := byID(preflight.Check(context.Background(), env))["inventory/berth"]
		if r.Status != c.want || (r.Status != preflight.Pass && !strings.Contains(r.Fix, "lucy preflight")) {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
	// Pinned in the space but not linked in lucy's bin directory: a warning, fixed by lucy preflight.
	env := fakeEnv(t, "linux", nil, nil)
	env.Tools = space(map[string][]string{"github:ar4mirez/berth": {"0.13.0"}}, nil)
	env.Dirs.Bin = t.TempDir()
	if r := byID(preflight.Check(context.Background(), env))["inventory/berth"]; r.Status != preflight.Warn || !strings.Contains(r.Fix, "run lucy preflight") {
		t.Errorf("pinned, not linked: %+v", r)
	}
	// berth is never run: its version comes from mise, not from berth.
	env = fakeEnv(t, "linux", map[string]string{"berth": ""}, nil)
	ran := false
	run := env.Run
	env.Run = func(ctx context.Context, name string, args ...string) (string, error) {
		ran = ran || name == "berth"
		return run(ctx, name, args...)
	}
	preflight.Check(context.Background(), env)
	if ran {
		t.Fatal("preflight ran berth")
	}
}
