package check_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/spec"
)

// The oracle is LUCY-VAL-001 and LUCY-VAL-006: build, test and lint run as plain processes, only
// failures shown, each stage's result reused for the same tree and stage config; the config is a
// CodeAnalysis AdapterBinding of type lucy-check, argv arrays only, read through an allowlist.

var ctx = context.Background()

func binding(t *testing.T, config string) spec.Result {
	t.Helper()
	res := spec.LoadFile("checks.yaml", []byte("apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: web-checks, namespace: acme }\n"+
		"spec:\n  interface: CodeAnalysis\n  type: lucy-check\n  version: 1.0.0\n  config:\n"+config))
	if len(res) != 1 || res[0].Resource == nil {
		t.Fatalf("not admitted: %+v", res)
	}
	return res[0]
}

func TestBindingFrom(t *testing.T) {
	c, ok, err := check.BindingFrom(*binding(t, "    runway: web\n    stages:\n      - { name: build, run: [go, build, ./...] }\n"+
		"      - { name: test, run: [go, test, ./...], timeout: 20m }\n      - { name: lint, run: [golangci-lint, run], enforcement: soft }\n").Resource)
	if err != nil || !ok || c.Org != "acme" || c.Runway != "web" || len(c.Stages) != 3 {
		t.Fatalf("%+v, %v, %v", c, ok, err)
	}
	if s := c.Stages[1]; s.Timeout != 20*time.Minute || s.Enforcement != check.Hard || strings.Join(s.Run, " ") != "go test ./..." {
		t.Fatalf("test stage %+v", s)
	}
	if c.Stages[0].Timeout != check.DefaultTimeout || c.Stages[2].Enforcement != check.Soft {
		t.Fatalf("defaults %+v", c.Stages)
	}
	for name, cfg := range map[string]string{
		"an unknown config key":    "    runway: web\n    shell: bash\n    stages: [ { name: b, run: [make] } ]\n",
		"an unknown stage key":     "    runway: web\n    stages: [ { name: b, run: [make], env: { A: b } } ]\n",
		"a shell string":           "    runway: web\n    stages: [ { name: b, run: 'make && make test' } ]\n",
		"a command line in run[0]": "    runway: web\n    stages: [ { name: b, run: ['make test'] } ]\n",
		"no stages":                "    runway: web\n    stages: []\n",
		"no runway":                "    stages: [ { name: b, run: [make] } ]\n",
		"a stage twice":            "    runway: web\n    stages: [ { name: b, run: [make] }, { name: b, run: [make, test] } ]\n",
		"a bad timeout":            "    runway: web\n    stages: [ { name: b, run: [make], timeout: 2h } ]\n",
		"a sub-second timeout":     "    runway: web\n    stages: [ { name: b, run: [make], timeout: 500ms } ]\n",
		"a fractional timeout":     "    runway: web\n    stages: [ { name: b, run: [make], timeout: 1m30.5s } ]\n",
		"a bad enforcement":        "    runway: web\n    stages: [ { name: b, run: [make], enforcement: maybe } ]\n",
		"a non-string argument":    "    runway: web\n    stages: [ { name: b, run: [make, 3] } ]\n",
	} {
		if _, ok, err := check.BindingFrom(*binding(t, cfg).Resource); !ok || err == nil {
			t.Errorf("%s: ok %v, err %v; want refused", name, ok, err)
		}
	}
	if c, _, _ := check.BindingFrom(*binding(t, "    runway: web\n    stages: [ { name: b, run: [make], timeout: 90s } ]\n").Resource); c.Stages[0].Timeout != 90*time.Second {
		t.Fatalf("a whole-second timeout: %+v", c)
	}
}

// One lucy-check binding per Runway: a Runway named by two or more, read or refused, has no checks,
// and each binding's Checks condition says why.
func TestBindingsOnePerRunway(t *testing.T) {
	named := func(name, config string) spec.Resource {
		r := *binding(t, config).Resource
		r.Metadata.Name = name
		return r
	}
	good := named("web-checks", "    runway: web\n    stages: [ { name: b, run: [make] } ]\n")
	other := named("web-more", "    runway: web\n    stages: [ { name: t, run: [make, test] } ]\n")
	refused := named("web-new", "    runway: web\n    stages: [ { name: b, run: [make], env: { A: b } } ]\n")
	api := named("api-checks", "    runway: api\n    stages: [ { name: b, run: [make] } ]\n")
	nameless := named("nameless", "    stages: [ { name: b, run: [make] } ]\n")
	cond := func(conds map[string]spec.Condition, r spec.Resource) spec.Condition { return conds[r.ID()] }

	by, conds := check.Bindings([]spec.Resource{good})
	if _, ok := by["acme/web"]; !ok || cond(conds, good).Status != spec.True || cond(conds, good).Reason != check.ReasonApplied {
		t.Fatalf("one binding: %v, %v", by, conds)
	}
	for name, pair := range map[string][2]spec.Resource{"two read": {good, other}, "one read, one refused": {good, refused}} {
		by, conds := check.Bindings([]spec.Resource{pair[0], pair[1], api, nameless})
		if _, ok := by["acme/web"]; ok || len(by) != 1 {
			t.Errorf("%s: web has checks: %v", name, by)
		}
		for i, r := range pair {
			c := cond(conds, r)
			if c.Type != check.ConditionChecks || c.Status != spec.False || c.Reason != check.ReasonConflict || !strings.Contains(c.Message, pair[1-i].ID()) {
				t.Errorf("%s: %s's condition %+v", name, r.ID(), c)
			}
		}
		if c := cond(conds, api); c.Reason != check.ReasonApplied {
			t.Errorf("%s: another Runway's binding: %+v", name, c)
		}
		if c := cond(conds, nameless); c.Status != spec.False || c.Reason != check.ReasonRefused || !strings.Contains(c.Message, "config.runway") {
			t.Errorf("%s: a binding naming no Runway: %+v", name, c)
		}
	}
	by, conds = check.Bindings([]spec.Resource{refused})
	if len(by) != 0 || cond(conds, refused).Reason != check.ReasonRefused {
		t.Fatalf("a refused binding alone: %v, %v", by, conds)
	}
}

// A failure's tail is valid UTF-8 and never over TailBytes, however its output ends.
func TestTailStaysWithinItsCap(t *testing.T) {
	for name, out := range map[string][]byte{
		"a long line of multibyte runes":      []byte(strings.Repeat("é", 5000)),
		"a long line with invalid bytes":      []byte(strings.Repeat("a\xff", 5000)),
		"a cut inside a rune, then a newline": append([]byte(strings.Repeat("€", 1500)), []byte("\nlast")...),
	} {
		tail := check.Tail(out)
		if len(tail) > check.TailBytes || !utf8.ValidString(tail) || tail == "" {
			t.Errorf("%s: %d bytes, valid %v", name, len(tail), utf8.ValidString(tail))
		}
	}
}

// repo makes a git work tree with one file.
func repo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "t@example.invalid"}, {"config", "user.name", "t"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write(t, dir, "a.txt", "one\n")
	return dir
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTreeHashFollowsTheWorkTree(t *testing.T) {
	dir := repo(t)
	h1, err := check.TreeHash(ctx, dir)
	if err != nil || len(h1) < 40 {
		t.Fatalf("%q, %v", h1, err)
	}
	if h2, _ := check.TreeHash(ctx, dir); h2 != h1 {
		t.Fatal("the same tree hashed twice differs")
	}
	write(t, dir, "b.txt", "two\n")
	h3, _ := check.TreeHash(ctx, dir)
	if h3 == h1 {
		t.Fatal("an untracked file did not change the hash")
	}
	write(t, dir, ".gitignore", "ignored.txt\n")
	h4, _ := check.TreeHash(ctx, dir)
	write(t, dir, "ignored.txt", "x\n")
	if h5, _ := check.TreeHash(ctx, dir); h5 != h4 {
		t.Fatal("an ignored file changed the hash")
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "index")); err == nil {
		t.Fatal("the work tree's own index was written")
	}
	if _, err := check.TreeHash(ctx, t.TempDir()); err == nil {
		t.Fatal("a directory that is not a git work tree was hashed")
	}
}

// A tracked file stays in the hash even when an ignore pattern matches it, and the work tree's own
// index is left as it was.
func TestTreeHashKeepsTrackedIgnoredFiles(t *testing.T) {
	dir := repo(t)
	write(t, dir, ".env.example", "A=1\n")
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "one")
	write(t, dir, ".gitignore", ".env*\n")
	h1, err := check.TreeHash(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	idx := filepath.Join(dir, ".git", "index")
	before, _ := os.ReadFile(idx)
	fi, _ := os.Stat(idx)
	write(t, dir, ".env.example", "A=2\n")
	h2, err := check.TreeHash(ctx, dir)
	if err != nil || h2 == h1 {
		t.Fatalf("a change to a tracked, ignored file: %q, %q, %v", h1, h2, err)
	}
	after, _ := os.ReadFile(idx)
	if fi2, err := os.Stat(idx); err != nil || !fi2.ModTime().Equal(fi.ModTime()) || string(after) != string(before) {
		t.Fatal("the work tree's own index was written")
	}
	if err := os.Remove(filepath.Join(dir, ".env.example")); err != nil {
		t.Fatal(err)
	}
	if h3, err := check.TreeHash(ctx, dir); err != nil || h3 == h2 || h3 == h1 {
		t.Fatalf("a deleted tracked, ignored file: %q, %v", h3, err)
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// committed makes a work tree whose files are all committed, and so whose hash is HEAD's tree.
func committed(t *testing.T, files ...string) string {
	t.Helper()
	dir := repo(t)
	for _, f := range files {
		write(t, dir, f, "v1\n")
	}
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "one")
	if h, err := check.TreeHash(ctx, dir); err != nil || h != gitIn(t, dir, "rev-parse", "HEAD^{tree}") {
		t.Fatalf("a clean tree: %q, %v", h, err)
	}
	return dir
}

// A file rewritten in place, same size, in the tick the index was written is hashed as it stands,
// as git itself would see it; and the work tree's own index keeps its bytes and its mtime.
func TestTreeHashRehashesARacyFile(t *testing.T) {
	dir := committed(t)
	gitIn(t, dir, "config", "core.trustctime", "false")
	gitIn(t, dir, "config", "core.checkStat", "minimal")
	idx := filepath.Join(dir, ".git", "index")
	fi, err := os.Stat(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m := fi.ModTime()
	write(t, dir, "a.txt", "two\n")
	for _, p := range []string{filepath.Join(dir, "a.txt"), idx} {
		if err := os.Chtimes(p, m, m); err != nil {
			t.Fatal(err)
		}
	}
	before, _ := os.ReadFile(idx)
	h, err := check.TreeHash(ctx, dir)
	if err != nil || h == gitIn(t, dir, "rev-parse", "HEAD^{tree}") {
		t.Fatalf("a racy rewrite was not hashed: %q, %v", h, err)
	}
	after, _ := os.ReadFile(idx)
	if fi, err := os.Stat(idx); err != nil || !fi.ModTime().Equal(m) || string(after) != string(before) {
		t.Fatalf("the work tree's own index changed: %v", err)
	}
}

// A file the work tree's index marks assume-unchanged or skip-worktree is hashed as it stands,
// changed or deleted.
func TestTreeHashIgnoresIndexFlags(t *testing.T) {
	for _, tc := range []struct {
		flag   string
		delete bool
	}{{"--assume-unchanged", false}, {"--skip-worktree", false}, {"--assume-unchanged", true}} {
		dir := committed(t, "b.txt")
		gitIn(t, dir, "update-index", tc.flag, "b.txt")
		if tc.delete {
			if err := os.Remove(filepath.Join(dir, "b.txt")); err != nil {
				t.Fatal(err)
			}
		} else {
			write(t, dir, "b.txt", "v2\n")
		}
		if h, err := check.TreeHash(ctx, dir); err != nil || h == gitIn(t, dir, "rev-parse", "HEAD^{tree}") {
			t.Errorf("%s (deleted %v): the change was not hashed: %q, %v", tc.flag, tc.delete, h, err)
		}
	}
}

// From a subdirectory, the hash is the whole work tree's, and sees a change outside it.
func TestTreeHashCoversTheWholeWorkTree(t *testing.T) {
	dir := committed(t)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, sub, "b.txt", "b\n")
	top, err1 := check.TreeHash(ctx, dir)
	below, err2 := check.TreeHash(ctx, sub)
	if err1 != nil || err2 != nil || top != below {
		t.Fatalf("top %q, sub %q: %v, %v", top, below, err1, err2)
	}
	write(t, dir, "a.txt", "changed\n")
	if h, err := check.TreeHash(ctx, sub); err != nil || h == below {
		t.Fatalf("a change outside the subdirectory: %q, %v", h, err)
	}
}

type memCache struct {
	kept    map[string]check.Result
	records int
}

func (m *memCache) Lookup(_ context.Context, keys []string) (map[string]check.Result, error) {
	out := map[string]check.Result{}
	for _, k := range keys {
		if r, ok := m.kept[k]; ok {
			out[k] = r
		}
	}
	return out, nil
}

func (m *memCache) Record(_ context.Context, rs []check.Result) error {
	m.records++
	for _, r := range rs {
		m.kept[r.Key] = r
	}
	return nil
}

func sh(name, script string, enforcement string) check.Stage {
	return check.Stage{Name: name, Run: []string{"sh", "-c", script}, Timeout: 10 * time.Second, Enforcement: enforcement}
}

func TestRunShowsFailuresAndReusesResults(t *testing.T) {
	dir := repo(t)
	cache := &memCache{kept: map[string]check.Result{}}
	r := &check.Runner{Cache: cache}
	counter := filepath.Join(t.TempDir(), "runs")
	cfg := check.Config{Org: "acme", Runway: "web", Stages: []check.Stage{
		sh("build", "echo built >> "+counter, check.Hard),
		sh("test", "for i in $(seq 1 100); do echo line $i; done; exit 3", check.Hard),
		sh("lint", "echo style; exit 1", check.Soft),
	}}
	rs, err := r.Run(ctx, dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rs[0].Outcome != check.Pass || rs[0].Tail != "" || rs[1].Outcome != check.Fail || rs[1].Exit != 3 || rs[2].Outcome != check.Fail {
		t.Fatalf("results %+v", rs)
	}
	if lines := strings.Split(rs[1].Tail, "\n"); len(lines) != check.TailLines || lines[len(lines)-1] != "line 100" {
		t.Fatalf("the failure's tail %q", rs[1].Tail)
	}
	if check.Passed(rs) || !rs[1].Failed() || rs[2].Failed() {
		t.Fatal("a failed hard stage must fail the check, a soft one must not")
	}
	// The same tree and configs: a pass is reused and does not run again; a fail is not reused, it
	// runs again, and shows the same output.
	rs2, err := r.Run(ctx, dir, cfg)
	if err != nil || !rs2[0].Cached || rs2[1].Cached || rs2[2].Cached || rs2[1].Outcome != check.Fail || rs2[1].Tail != rs[1].Tail {
		t.Fatalf("again: %+v, %v", rs2, err)
	}
	if b, _ := os.ReadFile(counter); strings.Count(string(b), "built") != 1 {
		t.Fatalf("the build ran %q", b)
	}
	// Another tree, or another stage config, runs again.
	write(t, dir, "c.txt", "three\n")
	if rs3, _ := r.Run(ctx, dir, cfg); rs3[0].Cached {
		t.Fatal("a changed tree reused a result")
	}
	cfg.Stages[0].Run = append(cfg.Stages[0].Run, "again")
	if rs4, _ := r.Run(ctx, dir, cfg); rs4[0].Cached || rs4[1].Cached {
		t.Fatalf("a changed stage config: %+v", rs4)
	}
}

func TestATimeoutStopsTheStage(t *testing.T) {
	dir := repo(t)
	s := check.Stage{Name: "hang", Run: []string{"sh", "-c", "sleep 30 & sleep 30"}, Timeout: 200 * time.Millisecond, Enforcement: check.Hard}
	start := time.Now()
	rs, err := (&check.Runner{}).Run(ctx, dir, check.Config{Stages: []check.Stage{s}})
	if err != nil || rs[0].Outcome != check.Timeout || !strings.Contains(rs[0].Tail, "ran past its timeout") {
		t.Fatalf("%+v, %v", rs, err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("the stage's processes were not stopped at its timeout")
	}
	rs, _ = (&check.Runner{}).Run(ctx, dir, check.Config{Stages: []check.Stage{{Name: "missing", Run: []string{"no-such-program-lucy"}, Timeout: time.Second, Enforcement: check.Hard}}})
	if rs[0].Outcome != check.Error || !rs[0].Failed() {
		t.Fatalf("a program that cannot start: %+v", rs[0])
	}
}

// A stage gets no credential from the caller's environment.
func TestStagesGetAScrubbedEnvironment(t *testing.T) {
	dir := repo(t)
	env := check.Scrubbed([]string{"PATH=" + os.Getenv("PATH"), "HOME=/h", "GITHUB_TOKEN=x", "ANTHROPIC_API_KEY=y", "LUCY_RUN_GATEWAY=/s", "SSH_AUTH_SOCK=/a", "AWS_SECRET_ACCESS_KEY=z", "LANG=C"})
	if strings.Join(env, " ") != "PATH="+os.Getenv("PATH")+" HOME=/h LANG=C" {
		t.Fatalf("scrubbed %v", env)
	}
	t.Setenv("GITHUB_TOKEN", "should-not-leak")
	rs, err := (&check.Runner{}).Run(ctx, dir, check.Config{Stages: []check.Stage{sh("env", "env; exit 1", check.Hard)}})
	if err != nil || strings.Contains(rs[0].Tail, "should-not-leak") || !strings.Contains(rs[0].Tail, "PATH=") {
		t.Fatalf("%+v, %v", rs, err)
	}
}

// A submodule is in the tree hash only by its gitlink: a clean one keeps caching as it is, and while
// one is dirty (changed, with an untracked file, or at another commit) nothing is reused or kept.
func TestADirtySubmoduleBypassesTheCache(t *testing.T) {
	for name, dirty := range map[string]func(t *testing.T, lib string){
		"clean":                 nil,
		"an uncommitted change": func(t *testing.T, lib string) { write(t, lib, "a.txt", "changed\n") },
		"an untracked file":     func(t *testing.T, lib string) { write(t, lib, "new.txt", "new\n") },
		"another commit": func(t *testing.T, lib string) {
			write(t, lib, "a.txt", "two\n")
			gitIn(t, lib, "commit", "-q", "-am", "two")
		},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := committed(t)
			dir := committed(t)
			gitIn(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", upstream, "lib")
			gitIn(t, dir, "commit", "-q", "-m", "lib")
			lib := filepath.Join(dir, "lib")
			gitIn(t, lib, "config", "user.email", "t@example.invalid")
			gitIn(t, lib, "config", "user.name", "t")
			cache := &memCache{kept: map[string]check.Result{}}
			r := &check.Runner{Cache: cache}
			cfg := check.Config{Stages: []check.Stage{sh("build", "exit 0", check.Hard)}}
			if rs, err := r.Run(ctx, dir, cfg); err != nil || rs[0].CacheBypassed != "" || cache.records != 1 {
				t.Fatalf("a clean submodule: %+v, %v", rs, err)
			}
			if dirty != nil {
				dirty(t, lib)
			}
			got, err := check.Uncovered(ctx, dir)
			rs, err2 := r.Run(ctx, dir, cfg)
			if err != nil || err2 != nil {
				t.Fatal(err, err2)
			}
			if dirty == nil {
				if len(got) != 0 || !rs[0].Cached || rs[0].CacheBypassed != "" || cache.records != 1 {
					t.Fatalf("clean: %v, %+v, %d records", got, rs, cache.records)
				}
				return
			}
			if strings.Join(got, ",") != "dirty submodule lib" || rs[0].Cached || rs[0].CacheBypassed != "dirty submodule lib" || cache.records != 1 {
				t.Fatalf("dirty: %v, %+v, %d records", got, rs, cache.records)
			}
		})
	}
}

// A nested repository that is not a registered submodule is in the tree hash only as a gitlink,
// so a change inside it is not covered: the cache is bypassed and the run says why.
func TestANestedRepositoryBypassesTheCache(t *testing.T) {
	dir := committed(t)
	lib := filepath.Join(dir, "lib")
	if err := os.Mkdir(lib, 0o700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, lib, "init", "-q")
	gitIn(t, lib, "config", "user.email", "t@example.invalid")
	gitIn(t, lib, "config", "user.name", "t")
	write(t, lib, "foo.go", "package lib\n")
	gitIn(t, lib, "add", "-A")
	gitIn(t, lib, "commit", "-q", "-m", "one")
	cache := &memCache{kept: map[string]check.Result{}}
	r := &check.Runner{Cache: cache}
	cfg := check.Config{Stages: []check.Stage{sh("build", "exit 0", check.Hard)}}
	const why = "nested repository lib is not a registered submodule"
	for _, change := range []string{"", "package lib // broken\n"} {
		if change != "" {
			write(t, lib, "foo.go", change)
		}
		got, err := check.Uncovered(ctx, dir)
		rs, err2 := r.Run(ctx, dir, cfg)
		if err != nil || err2 != nil || strings.Join(got, ",") != why || rs[0].Cached || rs[0].CacheBypassed != why || cache.records != 0 {
			t.Fatalf("change %q: %v, %+v, %d records, %v, %v", change, got, rs, cache.records, err, err2)
		}
	}
}

// withSubmodule makes a work tree with a committed submodule at lib, registered under name.
func withSubmodule(t *testing.T, name string) (dir, lib string) {
	t.Helper()
	upstream := committed(t)
	dir = committed(t)
	gitIn(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", "--name", name, upstream, "lib")
	gitIn(t, dir, "commit", "-q", "-m", "lib")
	lib = filepath.Join(dir, "lib")
	gitIn(t, lib, "config", "user.email", "t@example.invalid")
	gitIn(t, lib, "config", "user.name", "t")
	return dir, lib
}

// A submodule named in .gitmodules whose gitlink is not in the work tree's own index is not
// covered, even though git status calls it clean; one whose name holds a space is read right.
func TestASubmoduleOutOfTheIndexBypassesTheCache(t *testing.T) {
	cfg := check.Config{Stages: []check.Stage{sh("build", "exit 0", check.Hard)}}
	dir, lib := withSubmodule(t, "lib")
	gitIn(t, dir, "rm", "-q", "--cached", "lib")
	const why = "nested repository lib is a registered submodule not in the index"
	cache := &memCache{kept: map[string]check.Result{}}
	r := &check.Runner{Cache: cache}
	for _, change := range []string{"", "changed\n"} {
		if change != "" {
			write(t, lib, "a.txt", change)
		}
		got, err := check.Uncovered(ctx, dir)
		rs, err2 := r.Run(ctx, dir, cfg)
		if err != nil || err2 != nil || strings.Join(got, ",") != why || rs[0].Cached || rs[0].CacheBypassed != why || cache.records != 0 {
			t.Fatalf("change %q: %v, %+v, %d records, %v, %v", change, got, rs, cache.records, err, err2)
		}
	}

	dir, _ = withSubmodule(t, "my lib")
	cache = &memCache{kept: map[string]check.Result{}}
	r = &check.Runner{Cache: cache}
	if got, err := check.Uncovered(ctx, dir); err != nil || len(got) != 0 {
		t.Fatalf("a clean submodule named with a space: %v, %v", got, err)
	}
	_, _ = r.Run(ctx, dir, cfg)
	if rs, err := r.Run(ctx, dir, cfg); err != nil || !rs[0].Cached || cache.records != 1 {
		t.Fatalf("a clean submodule named with a space did not reuse: %+v, %v", rs, err)
	}
}

// elsewhere is a StageRunner that answers what a test says, and records what it was asked.
type elsewhere struct {
	asked  [][]string
	answer func([]check.Stage) []check.Result
}

func (e *elsewhere) RunStages(_ context.Context, stages []check.Stage) ([]check.Result, error) {
	var names []string
	for _, s := range stages {
		names = append(names, s.Name)
	}
	e.asked = append(e.asked, names)
	return e.answer(stages), nil
}

// With a StageRunner (an org's container, D16), the stages run there and nothing runs here: only the
// stages the cache does not answer are sent, and Run keys and keeps each result from its own hash
// of the work tree. It takes from the other side only a stage's outcome, exit, tail and duration:
// a tree, key or enforcement it claims is ignored, a result for another stage or with an unknown
// outcome is an error, and a count that does not match fails the run.
func TestStagesRunElsewhereAreKeyedHere(t *testing.T) {
	dir := repo(t)
	cache := &memCache{kept: map[string]check.Result{}}
	counter := filepath.Join(t.TempDir(), "here")
	cfg := check.Config{Org: "acme", Runway: "web", Stages: []check.Stage{
		sh("build", "echo ran >> "+counter, check.Hard),
		sh("test", "echo ran >> "+counter, check.Hard),
		sh("lint", "echo ran >> "+counter, check.Soft),
	}}
	forged := func(stages []check.Stage) []check.Result {
		return []check.Result{
			{Stage: "build", Outcome: check.Pass, Tree: "forged", Key: "forged", Enforcement: check.Soft, Duration: time.Second},
			{Stage: "test", Outcome: check.Fail, Exit: 3, Tail: "TestLogin failed"},
			{Stage: "lint", Outcome: "skipped"},
		}[:len(stages)]
	}
	e := &elsewhere{answer: forged}
	r := &check.Runner{Cache: cache, Stages: e}
	rs, err := r.Run(ctx, dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(counter); err == nil {
		t.Fatal("a stage ran here")
	}
	if rs[0].Outcome != check.Pass || rs[0].Tree == "forged" || rs[0].Key != cfg.Stages[0].Key(rs[0].Tree) || rs[0].Enforcement != check.Hard {
		t.Fatalf("the build's result %+v", rs[0])
	}
	if rs[1].Outcome != check.Fail || rs[1].Exit != 3 || rs[1].Tail != "TestLogin failed" || !rs[1].Failed() {
		t.Fatalf("the test's result %+v", rs[1])
	}
	if rs[2].Outcome != check.Error || !strings.Contains(rs[2].Tail, "no outcome lucy knows") {
		t.Fatalf("the lint's result %+v", rs[2])
	}
	// The kept pass is reused; the fail is run again, as is the stage whose result was an error.
	if _, err := r.Run(ctx, dir, cfg); err != nil {
		t.Fatal(err)
	}
	if len(e.asked) != 2 || !slices.Equal(e.asked[0], []string{"build", "test", "lint"}) || !slices.Equal(e.asked[1], []string{"test", "lint"}) {
		t.Fatalf("asked %q", e.asked)
	}
	e.answer = func([]check.Stage) []check.Result { return []check.Result{{Stage: "test", Outcome: check.Pass}} }
	write(t, dir, "b.txt", "two\n")
	if rs, err := r.Run(ctx, dir, cfg); err == nil {
		t.Fatalf("a short answer was taken: %+v", rs)
	}
	e.answer = func(stages []check.Stage) []check.Result {
		out := make([]check.Result, len(stages))
		for i := range out {
			out[i] = check.Result{Stage: "another", Outcome: check.Pass}
		}
		return out
	}
	if rs, err := r.Run(ctx, dir, cfg); err != nil || rs[0].Outcome != check.Error || !strings.Contains(rs[0].Tail, "named another stage") {
		t.Fatalf("a result for another stage: %+v, %v", rs, err)
	}
}

// ServeStages, `lucy check-stages` in the container, runs the stages it reads where it is and
// writes their results; it refuses input it cannot take.
func TestServeStages(t *testing.T) {
	dir := t.TempDir()
	in, err := json.Marshal([]check.Stage{sh("where", "pwd -P", check.Hard), sh("fails", "echo broken; exit 4", check.Hard)})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := check.ServeStages(ctx, dir, check.Scrubbed(os.Environ()), bytes.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var rs []check.Result
	if err := json.Unmarshal(out.Bytes(), &rs); err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 || rs[0].Outcome != check.Pass || rs[1].Outcome != check.Fail || rs[1].Exit != 4 || rs[1].Tail != "broken" {
		t.Fatalf("results %+v", rs)
	}
	for name, input := range map[string]string{
		"not JSON":      "stages",
		"no command":    `[{"name":"x","run":[],"timeout":1000000000}]`,
		"no timeout":    `[{"name":"x","run":["true"]}]`,
		"too many":      "[" + strings.Repeat(`{"name":"x","run":["true"],"timeout":1000000000},`, check.MaxStages) + `{"name":"x","run":["true"],"timeout":1000000000}]`,
		"over its size": strings.Repeat(" ", check.MaxStagesInput+1),
	} {
		if err := check.ServeStages(ctx, dir, nil, strings.NewReader(input), io.Discard); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
}

// `lucy check-stages` removes the checkout it ran in once its results are written: a real
// directory strictly inside the root, named as the runner names a check's checkout. A symlink in
// it goes as a link, never followed. Anything else is kept, and why is said.
func TestRemoveCheckout(t *testing.T) {
	resolved := func(dir string) string {
		t.Helper()
		r, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	mkdir := func(dir string) string {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	root := resolved(t.TempDir())
	outside := resolved(t.TempDir())
	target := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(target, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	dir := mkdir(filepath.Join(root, "lucy-0123456789ab-c1"))
	if err := os.Symlink(outside, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	in, err := json.Marshal([]check.Stage{sh("where", "pwd -P", check.Hard)})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := check.ServeStages(ctx, dir, check.Scrubbed(os.Environ()), bytes.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if err := check.RemoveCheckout(root, dir); err != nil {
		t.Fatal(err)
	}
	var rs []check.Result
	if err := json.Unmarshal(out.Bytes(), &rs); err != nil || len(rs) != 1 || rs[0].Outcome != check.Pass {
		t.Fatalf("results %+v, %v", rs, err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("the checkout is still there: %v", err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep\n" {
		t.Fatalf("the symlink's target was touched: %q, %v", b, err)
	}

	itself := mkdir(filepath.Join(root, "lucy-0123456789ab-c9"))
	link := filepath.Join(root, "lucy-0123456789ab-c3")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	holdsHome := mkdir(filepath.Join(root, "lucy-0123456789ab-c4"))
	t.Setenv("HOME", mkdir(filepath.Join(holdsHome, "home")))
	for name, c := range map[string]struct{ root, dir string }{
		"outside the root": {root, mkdir(filepath.Join(outside, "lucy-0123456789ab-c2"))},
		"the root itself":  {itself, itself},
		"another name":     {root, mkdir(filepath.Join(root, "src"))},
		"a symlink":        {root, link},
		"holding the home": {root, holdsHome},
		"a relative root":  {"tmp", mkdir(filepath.Join(root, "lucy-0123456789ab-c5"))},
		"an unclean root":  {root + "/", mkdir(filepath.Join(root, "lucy-0123456789ab-c6"))},
	} {
		if err := check.RemoveCheckout(c.root, c.dir); err == nil {
			t.Errorf("%s: %s was removed", name, c.dir)
		}
		if _, err := os.Lstat(c.dir); err != nil {
			t.Errorf("%s: %s is gone: %v", name, c.dir, err)
		}
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep\n" {
		t.Fatalf("the symlink's target was touched: %q, %v", b, err)
	}
}
