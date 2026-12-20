package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/peerns"
	"github.com/ar4mirez/lucy/internal/preflight"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
	"github.com/ar4mirez/lucy/internal/testenv"
)

// The default runner id is a valid id that names the process, for any org, however long.
func TestDefaultRunnerID(t *testing.T) {
	pid := "-" + strconv.Itoa(os.Getpid())
	for _, org := range []string{"acme", "Ar4mirez", "_x", "", strings.Repeat("o", 200)} {
		id := defaultRunnerID(org)
		if err := runner.CheckRunnerID(id); err != nil || !strings.HasSuffix(id, pid) {
			t.Errorf("org %q: id %q, %v", org, id, err)
		}
	}
	if a, b := defaultRunnerID("acme"), defaultRunnerID("beta"); a == b {
		t.Errorf("two orgs share the id %q", a)
	}
}

// shortRunnerRoot returns a fresh directory directly under /tmp, removed when t ends. A run's
// gateway socket lives under the runner root and a Unix socket path holds about 107 bytes, but
// lucy check puts $TMPDIR on a long path, so a root built under $TMPDIR (t.TempDir, os.MkdirTemp
// with an empty dir) can be refused. The refusals these tests look for come from somewhere else.
func shortRunnerRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "l")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

// A --root that is short as written but resolves through a symlink to a path too long for a run's
// gateway socket is refused before the runner starts.
func TestRunnerRefusesARootTooLongOnceResolved(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("d", 90))
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}
	links := shortRunnerRoot(t)
	link := filepath.Join(links, "r")
	if err := os.Symlink(long, link); err != nil {
		t.Fatal(err)
	}
	if err := runner.CheckRunGatewayRoot(link); err != nil {
		t.Fatalf("the link itself is short enough: %v", err)
	}
	code, _, errOut := lucy("runner", "--org", "acme", "--root", link, "--socket", filepath.Join(links, "none.sock"), "--", "true")
	if code != 2 || !strings.Contains(errOut, "--root") {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
}

// A runner placed in a container is refused before it dials the daemon when it cannot run one: off
// Linux, without a harness, or without berth's socket and the runs directory.
func TestRunnerContainerPlacementNeedsItsSetup(t *testing.T) {
	testenv.Isolate(t)
	sock := filepath.Join(t.TempDir(), "none.sock")
	runs := t.TempDir()
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no harness":        {[]string{"--berth-socket", "/run/berth.sock", "--runs-dir", runs, "--", "true"}, "needs --harness"},
		"no runs dir":       {[]string{"--harness", "claude-code", "--berth-socket", "/run/berth.sock"}, "needs --runs-dir"},
		"a relative socket": {[]string{"--harness", "claude-code", "--berth-socket", "berth.sock", "--runs-dir", runs}, "absolute paths"},
		"a relative mount":  {[]string{"--harness", "claude-code", "--berth-socket", "/run/berth.sock", "--runs-dir", runs, "--mount-dir", "mounts"}, "absolute paths"},
	} {
		want := c.want
		if !peerns.Supported {
			want = "container placement needs Linux"
		}
		args := append([]string{"runner", "--org", "acme", "--placement", "container", "--socket", sock}, c.args...)
		code, _, errOut := lucy(args...)
		if code != 2 || !strings.Contains(errOut, want) || strings.Contains(errOut, "not running") {
			t.Errorf("%s: code %d stderr %q", name, code, errOut)
		}
	}
}

// Only a container's network is narrowed to a run's egress set: a host runner refuses
// --require-egress before it dials the daemon.
func TestRunnerRequireEgressNeedsAContainer(t *testing.T) {
	testenv.Isolate(t)
	sock := filepath.Join(t.TempDir(), "none.sock")
	code, _, errOut := lucy("runner", "--org", "acme", "--socket", sock, "--require-egress", "--", "true")
	if code != 2 || !strings.Contains(errOut, "--require-egress needs --placement container") {
		t.Fatalf("code %d stderr %q", code, errOut)
	}
}

// runwayEgress reads a Runway's egress set from the daemon's resources, and tells a Runway that
// names none from one whose set is empty.
func TestRunwayEgressReadsTheRunwaysSet(t *testing.T) {
	dir := t.TempDir()
	doc := "apiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: web, namespace: acme }\nspec: { repository: acme/web, egress: [proxy.golang.org, '@python'] }\n" +
		"---\napiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: docs, namespace: acme }\nspec: { repository: acme/docs }\n" +
		"---\napiVersion: lucy/v1alpha1\nkind: Runway\nmetadata: { name: offline, namespace: acme }\nspec: { repository: acme/offline, egress: [] }\n"
	if err := os.WriteFile(filepath.Join(dir, "runways.yaml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	egress := runwayEgress(dir)
	if hosts, declared, err := egress("acme", "web"); err != nil || !declared || !slices.Equal(hosts, []string{"proxy.golang.org", "@python"}) {
		t.Fatalf("web: %q, %v, %v", hosts, declared, err)
	}
	if hosts, declared, err := egress("acme", "docs"); err != nil || declared || len(hosts) != 0 {
		t.Fatalf("docs, which names no egress set: %q, %v, %v", hosts, declared, err)
	}
	if hosts, declared, err := egress("acme", "offline"); err != nil || !declared || len(hosts) != 0 {
		t.Fatalf("offline, whose egress set is empty: %q, %v, %v", hosts, declared, err)
	}
	if _, _, err := egress("acme", "none"); err == nil {
		t.Fatal("a Runway that is not there has an egress set")
	}
}

// A runner placed in a container opens berth from its org's Sandbox binding, before it dials the
// daemon, and says what is missing when it cannot (LUCY-SBX-002).
func TestRunnerContainerPlacementOpensBerthFromTheOrgsBinding(t *testing.T) {
	testenv.Isolate(t)
	sock := filepath.Join(t.TempDir(), "none.sock")
	runs := t.TempDir()
	resources := t.TempDir()
	args := []string{"runner", "--org", "acme", "--placement", "container", "--socket", sock, "--harness", "claude-code",
		"--runs-dir", runs, "--resources", resources, "--root", shortRunnerRoot(t)}
	code, _, errOut := lucy(args...)
	if !peerns.Supported {
		// Container placement is refused before the binding is read.
		if code != 2 || !strings.Contains(errOut, "container placement needs Linux") {
			t.Fatalf("off Linux: code %d stderr %q", code, errOut)
		}
		return
	}
	if code != 2 || !strings.Contains(errOut, "org \"acme\" has no Sandbox binding") || !strings.Contains(errOut, "--berth-socket") {
		t.Fatalf("no binding: code %d stderr %q", code, errOut)
	}
}

// openContainerProvider reads the org's binding from the resources and talks to the berth it
// names; --berth-socket overrides it; a binding of another org, an org with two, one that does
// not open and one the daemon would refuse are none the org's.
func TestOpenContainerProvider(t *testing.T) {
	fake := berthtest.Start(t, "acme", "beta")
	other := berthtest.Start(t, "acme")
	fake.SetRunning("acme", true)
	bind := func(dir, file, org, name, socket string) {
		t.Helper()
		doc := "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: " + name + ", namespace: " + org + " }\n" +
			"spec: { interface: Sandbox, type: berth, version: 1.0.0, config: { socket: " + socket + " } }\n"
		if err := os.WriteFile(filepath.Join(dir, file), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()

	dir := t.TempDir()
	bind(dir, "acme.yaml", "acme", "berth", fake.Socket)
	bind(dir, "beta.yaml", "beta", "berth", other.Socket)
	prov, err := openContainerProvider(dir, "acme", "")
	if err != nil {
		t.Fatal(err)
	}
	if st, err := prov.Status(ctx, "acme"); err != nil || !st.Running {
		t.Fatalf("acme's binding: running %v, %v", st.Running, err)
	}
	if st, err := prov.Status(ctx, "beta"); err != nil || st.Running {
		t.Fatalf("beta's org on acme's berth: %+v, %v", st, err)
	}

	// An explicit socket wins over the binding, with no resources read at all.
	prov, err = openContainerProvider(filepath.Join(dir, "missing"), "acme", other.Socket)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := prov.Status(ctx, "acme"); err != nil || st.Running {
		t.Fatalf("override: %+v, %v", st, err)
	}

	for name, c := range map[string]struct {
		files func(dir string)
		org   string
		want  string
	}{
		"no resources directory": {func(string) {}, "acme", "has no Sandbox binding"},
		"another org's binding":  {func(d string) { bind(d, "a.yaml", "beta", "berth", fake.Socket) }, "acme", "has no Sandbox binding"},
		"two bindings": {func(d string) {
			bind(d, "a.yaml", "acme", "one", fake.Socket)
			bind(d, "b.yaml", "acme", "two", other.Socket)
		}, "acme", "2 Sandbox bindings"},
		"a socket that is not absolute": {func(d string) { bind(d, "a.yaml", "acme", "berth", "berth.sock") }, "acme", "socket"},
		"an unknown provider": {func(d string) {
			doc := "apiVersion: ai-sdlc.io/v1alpha1\nkind: AdapterBinding\nmetadata: { name: x, namespace: acme }\nspec: { interface: Sandbox, type: nope, version: 1.0.0 }\n"
			if err := os.WriteFile(filepath.Join(d, "a.yaml"), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "acme", "no provider of this type"},
	} {
		d := t.TempDir()
		c.files(d)
		if _, err := openContainerProvider(d, c.org, ""); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	missing := filepath.Join(t.TempDir(), "none")
	if _, err := openContainerProvider(missing, "acme", ""); !errors.Is(err, sandbox.ErrNoBinding) {
		t.Errorf("a resources directory that does not exist: %v", err)
	}
}

// A runner for one org refuses a root another org's runner has used, before it dials the daemon.
func TestRunnerRefusesAnotherOrgsRoot(t *testing.T) {
	// The temp dir itself is the root: a run's gateway socket path must stay short, and on macOS
	// the resolved temp dir (/private/var/folders/...) leaves no room for a subdirectory.
	root := shortRunnerRoot(t)
	sock := filepath.Join(root, "none.sock")
	if err := runner.ClaimRoot(root, "acme"); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := lucy("runner", "--org", "beta", "--root", root, "--socket", sock, "--", "true")
	if code != 2 || !strings.Contains(errOut, `bound to org "acme"`) || !strings.Contains(errOut, "help:") {
		t.Fatalf("beta: code %d stderr %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(root, "home")); !os.IsNotExist(err) {
		t.Fatalf("beta's runner made a home in acme's root: %v", err)
	}
}

// lucy runner drain signals only the live runners that match, then waits until each has exited.
func TestRunnerDrain(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	reg, err := runnerRegistry()
	if err != nil {
		t.Fatal(err)
	}
	releases := map[string]func() error{}
	for _, r := range []struct{ id, org string }{{"acme-1", "acme"}, {"acme-2", "acme"}, {"beta-1", "beta"}} {
		release, err := runner.Register(reg, r.id, r.org)
		if err != nil {
			t.Fatal(err)
		}
		releases[r.id] = release
	}
	t.Cleanup(func() {
		for _, rel := range releases {
			_ = rel() // a release already done fails; that is fine here
		}
	})
	var signalled []int
	drainSignal, drainPoll = func(pid int) error { signalled = append(signalled, pid); return nil }, time.Millisecond
	t.Cleanup(func() {
		drainSignal = func(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
		drainPoll = 500 * time.Millisecond
	})

	var out, errb bytes.Buffer
	if code := runRunner([]string{"drain", "--org", "acme", "--no-wait"}, &out, &errb); code != 0 {
		t.Fatalf("drain --no-wait: %d, %s", code, errb.String())
	}
	if len(signalled) != 2 || signalled[0] != os.Getpid() || !strings.Contains(out.String(), "draining runner acme-1 of org acme") ||
		!strings.Contains(out.String(), "draining runner acme-2") || strings.Contains(out.String(), "beta") {
		t.Fatalf("signalled %v, output %q", signalled, out.String())
	}

	// Waiting: the runner exits (its registration is released) after the signal.
	signalled = nil
	drainSignal = func(pid int) error {
		signalled = append(signalled, pid)
		go func() { time.Sleep(20 * time.Millisecond); _ = releases["beta-1"]() }()
		return nil
	}
	out.Reset()
	if code := runRunner([]string{"drain", "--id", "beta-1"}, &out, &errb); code != 0 {
		t.Fatalf("drain --id: %d, %s", code, errb.String())
	}
	if len(signalled) != 1 || !strings.Contains(out.String(), "runner beta-1 drained and exited") {
		t.Fatalf("signalled %v, output %q", signalled, out.String())
	}

	// A runner that exited between the listing and the signal: reported, not waited for.
	drainSignal = func(pid int) error { return syscall.ESRCH }
	out.Reset()
	errb.Reset()
	if code := runRunner([]string{"drain", "--org", "acme"}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "runner acme-1 already exited") || !strings.Contains(out.String(), "runner acme-2 already exited") {
		t.Fatalf("already exited: %d, %q, %q", code, out.String(), errb.String())
	}
	drainSignal = func(pid int) error { return syscall.EPERM }
	if code := runRunner([]string{"drain", "--org", "acme"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "drain runner acme-1") {
		t.Fatalf("a signal error: %d, %q", code, errb.String())
	}

	errb.Reset()
	if code := runRunner([]string{"drain", "--org", "gamma"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "no live runner matches") {
		t.Fatalf("no match: %d, %q", code, errb.String())
	}
	if code := runRunner([]string{"drain", "extra"}, &out, &errb); code != 2 {
		t.Fatalf("an argument: %d", code)
	}
}

// The first SIGTERM drains the runner and keeps it running; a second one stops it, as Ctrl-C or
// SIGHUP does at once.
func TestRunnerSignals(t *testing.T) {
	for _, c := range []struct {
		name   string
		sigs   []os.Signal
		drain  bool
		cancel bool
	}{
		{"SIGTERM drains", []os.Signal{syscall.SIGTERM}, true, false},
		{"a second SIGTERM stops", []os.Signal{syscall.SIGTERM, syscall.SIGTERM}, true, true},
		{"Ctrl-C stops", []os.Signal{os.Interrupt}, false, true},
		{"SIGHUP stops", []os.Signal{syscall.SIGHUP}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var feed chan<- os.Signal
			runnerSignals = func(ch chan<- os.Signal) func() { feed = ch; return func() {} }
			t.Cleanup(func() { runnerSignals = defaultRunnerSignals })
			r, err := runner.New(runner.Config{ID: "r1", Org: "acme", Protocol: idleProtocol{}, Executor: noExecutor{},
				Log: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			stop := watchRunnerSignals(ctx, r, cancel, slog.New(slog.DiscardHandler))
			for _, s := range c.sigs {
				feed <- s
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) && (r.Draining() != c.drain || (ctx.Err() != nil) != c.cancel) {
				time.Sleep(time.Millisecond)
			}
			if r.Draining() != c.drain || (ctx.Err() != nil) != c.cancel {
				t.Fatalf("draining %v, stopped %v", r.Draining(), ctx.Err() != nil)
			}
			stop()
		})
	}
}

type idleProtocol struct{}

func (idleProtocol) Queued(context.Context, runner.Placement, string) (int, error) { return 0, nil }
func (idleProtocol) Lease(context.Context, string, runner.Placement, string, time.Duration) (runner.Lease, bool, error) {
	return runner.Lease{}, false, nil
}
func (idleProtocol) Heartbeat(context.Context, string, string, int64, time.Duration, []runner.Event, string) (runner.Beat, error) {
	return runner.Beat{}, runner.ErrFenced
}
func (idleProtocol) Finish(context.Context, string, string, int64, runner.Result) error { return nil }

type noExecutor struct{}

func (noExecutor) Start(context.Context, runner.Lease) (runner.Execution, error) {
	return nil, errors.New("no work in this test")
}

// lucy launches the harness it installed: lucy runner's default claude is lucy's link in its bin
// directory when there is one, over another claude on PATH, and the runner's version check and
// launch run that same program; with no link, claude on PATH as before.
func TestRunnerHarnessProgramPrefersLucysLink(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	onPath, installs := filepath.Join(dir, "path"), filepath.Join(dir, "installs")
	for _, d := range []string{onPath, installs} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A claude reports its version, and records that it was launched for a session.
	claude := func(p, v string) {
		script := "#!/bin/sh\ncase \"$*\" in *--version*) echo \"" + v + " (Claude Code)\" ;; *) echo " + p + " >> " + filepath.Join(dir, "launched") + " ;; esac\n"
		if err := os.WriteFile(p, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	claude(filepath.Join(onPath, "claude"), "0.0.1")
	t.Setenv("PATH", onPath+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	start := func() error {
		t.Helper()
		adapter, command, ok := runnerHarness(claudecode.Name, nil)
		if !ok {
			t.Fatal("claude-code is not a harness")
		}
		root := filepath.Join(t.TempDir(), "runner")
		if err := os.MkdirAll(filepath.Join(root, "home"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "home", ".claude.json"), []byte(`{"oauthAccount": {"emailAddress": "pilot@example.test"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		ex := &runner.ProcessExecutor{Root: root, Home: t.TempDir(), Command: command, Harness: adapter, StopGrace: time.Second}
		x, err := ex.Start(context.Background(), runner.Lease{Task: runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "work", Base: "main"},
			Runner: "r1", Fence: 1})
		if err != nil {
			return err
		}
		for deadline := time.Now().Add(20 * time.Second); x.Poll().Result == nil; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the session did not end")
			}
		}
		return nil
	}
	// No link: claude on PATH, checked and refused for its version.
	if err := start(); !errors.Is(err, harness.ErrUnpinned) {
		t.Fatalf("no link: %v, want the PATH claude refused", err)
	}
	space := preflight.SpaceIn(filepath.Join(dir, "data", "lucy"))
	if err := os.MkdirAll(space.Bin, 0o700); err != nil {
		t.Fatal(err)
	}
	// A regular file in bin is not lucy's link: PATH still.
	claude(filepath.Join(space.Bin, "claude"), claudecode.Pinned)
	if err := start(); !errors.Is(err, harness.ErrUnpinned) {
		t.Fatalf("a file in bin: %v, want the PATH claude refused", err)
	}
	if err := os.Remove(filepath.Join(space.Bin, "claude")); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(installs, "claude")
	claude(linked, claudecode.Pinned)
	if err := os.Symlink(linked, filepath.Join(space.Bin, "claude")); err != nil {
		t.Fatal(err)
	}
	if err := start(); err != nil {
		t.Fatalf("with lucy's link: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "launched")); err != nil || strings.TrimSpace(string(b)) != linked {
		t.Fatalf("launched %q %v, want lucy's link to %s", b, err, linked)
	}
}
