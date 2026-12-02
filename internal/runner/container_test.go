//go:build unix

package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/gitsock"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/pilotio"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
	"github.com/ar4mirez/lucy/internal/tower"
)

// fakeContainer is berth for the container path's tests: the org's state and placement keys come
// from the fake berth over its API, and a started process runs here, as the real shim (pilotio)
// with the test binary as the harness, dialing the run's I/O socket through the runs directory
// as the container would through its mount. Nothing touches a container.
type fakeContainer struct {
	*berth.Client
	runsDir   string
	mountDir  string
	mu        sync.Mutex
	tweak     func(map[string]any) // forges the token the process sends
	hold      chan struct{}        // when set, the next placement check waits for it to close
	verifying chan struct{}        // told when a placement check waits on hold
	started   []sandbox.ProcessSpec
	stopped   []string
	env       map[string]string // more of the container's environment, as the org's own
}

func (f *fakeContainer) StartProcess(_ context.Context, org, name string, spec sandbox.ProcessSpec) (sandbox.Process, error) {
	f.mu.Lock()
	f.started = append(f.started, spec)
	tweak := f.tweak
	f.mu.Unlock()
	i := slices.Index(spec.Argv, "--")
	if i < 0 || len(spec.Argv) < i+2 || spec.Argv[1] != "pilot-io" || spec.Argv[2] != "--socket" {
		return sandbox.Process{}, errors.New("not a pilot-io process")
	}
	// The runs directory is mounted at mountDir in the container: here, a path under it is the
	// runs directory's.
	argv := slices.Clone(spec.Argv)
	for j, a := range argv {
		if rest, ok := strings.CutPrefix(a, f.mountDir+"/"); ok {
			argv[j] = filepath.Join(f.runsDir, rest)
		}
	}
	sock := argv[3]
	env := []string{"PATH=" + os.Getenv("PATH")}
	for k, v := range f.env {
		env = append(env, k+"="+v)
	}
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}
	argv = argv[i+1:]
	token := berthtest.PlacementToken(org, name, time.Now(), tweak)
	go func() {
		c, err := net.Dial("unix", sock)
		if err != nil {
			return // the run was stopped before its process ran: the run's result says so
		}
		_, _ = pilotio.RunShim(context.Background(), c, token, argv, env)
	}()
	return sandbox.Process{Org: org, Name: name, State: "running", PID: 1}, nil
}

func (f *fakeContainer) PlacementKeys(ctx context.Context) ([]sandbox.PlacementKey, error) {
	f.mu.Lock()
	hold := f.hold
	f.hold = nil
	f.mu.Unlock()
	if hold != nil {
		f.verifying <- struct{}{}
		<-hold
	}
	return f.Client.PlacementKeys(context.WithoutCancel(ctx))
}

func (f *fakeContainer) StopProcess(_ context.Context, org, name string) (sandbox.Process, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, name)
	return sandbox.Process{Org: org, Name: name, State: "exited"}, nil
}

func containerFixture(t *testing.T, tweak func(map[string]any)) (procFixture, *fakeContainer) {
	t.Helper()
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	b := berthtest.Start(t, "acme")
	b.SetRunning("acme", true)
	cl, err := berth.New(berth.Options{Socket: b.Socket})
	if err != nil {
		t.Fatal(err)
	}
	runs, err := os.MkdirTemp("", "runs") // short: a Unix socket's path is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runs) }) // a temp dir this test made
	fc := &fakeContainer{Client: cl, runsDir: runs, mountDir: "/run/berth-mounts/lucy", tweak: tweak}
	pf.ex.Container = &ContainerPlacement{Provider: fc, RunsDir: runs, MountDir: "/run/berth-mounts/lucy",
		Command: pf.ex.Command, Accept: 3 * time.Second}
	return pf, fc
}

// A run's Pilot in its org's container (D16): the runner starts `lucy pilot-io` there as a
// supervised process with a placement token, verifies the token before anything else, and drives
// the harness over the run's I/O socket. Nothing of the host (its home, lucy's state, the scratch
// directory, a gateway socket) is in what the process is started with, and the process is
// removed when the run ends.
func TestAContainerRunDrivesItsHarnessOverTheSocket(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if res.Outcome != OutcomeDone || res.CostMicros != 41200 || !slices.Contains(lines, "I will fix the failing test.") {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	if len(fc.started) != 1 || len(fc.stopped) != 1 || fc.stopped[0] != processName("f1#2") {
		t.Fatalf("started %+v, stopped %v", fc.started, fc.stopped)
	}
	spec := fc.started[0]
	if !spec.Placement || spec.Cwd != "/workspace" || spec.Argv[0] != "lucy" || spec.Argv[3] != "/run/berth-mounts/lucy/"+processName("f1#2")+".io" {
		t.Fatalf("the process: %+v", spec)
	}
	everything := strings.Join(spec.Argv, " ")
	for k, v := range spec.Env {
		everything += " " + k + "=" + v
	}
	// The test's harness is the test binary, a host path by necessity; the runner's root (its
	// scratch, the org's home, the gateway socket) and the user's home it was given must not reach.
	for _, host := range []string{pf.root, pf.home} {
		if host != "" && strings.Contains(everything, host) {
			t.Errorf("a host path (%s) reaches the container: %s", host, everything)
		}
	}
	for _, k := range []string{"HOME", "TMPDIR", "PATH", "LUCY_RUN_GATEWAY"} {
		if _, ok := spec.Env[k]; ok {
			t.Errorf("the container's process is given %s", k)
		}
	}
	if left, _ := os.ReadDir(fc.runsDir); len(left) != 0 {
		t.Errorf("the run's socket is left: %v", left)
	}
	if left := scratchLeft(t, pf.root); len(left) != 0 {
		t.Errorf("scratch left: %v", left)
	}
}

// A placement token for another org, or forged, starts nothing: the run fails without its harness
// ever running.
func TestAContainerRunNeedsItsPlacement(t *testing.T) {
	pf, fc := containerFixture(t, func(m map[string]any) { m["org"] = "globex" })
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if res.Outcome != OutcomeFailed || !strings.Contains(res.Reason, "did not prove its placement") || slices.Contains(lines, "I will fix the failing test.") {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	if left, _ := os.ReadDir(fc.runsDir); len(left) != 0 {
		t.Errorf("the run's socket is left: %v", left)
	}
	// The failed run left nothing holding the org's container: the next run of the org starts and
	// finishes.
	fc.mu.Lock()
	fc.tweak = nil
	fc.mu.Unlock()
	next := procLease("harness - " + transcript(t, "done"))
	next.Run = "f2#1"
	if x, err = pf.ex.Start(context.Background(), next); err != nil {
		t.Fatalf("a run after a failed placement: %v", err)
	}
	if lines, res = drain(t, x); res.Outcome != OutcomeDone {
		t.Fatalf("a run after a failed placement: %+v; events %q", res, lines)
	}
}

// A run stopped while the shim's placement is being verified ends stopped, whatever the check
// answers after, and the org's container is free again: the next run of the org starts and
// finishes.
func TestAContainerRunStoppedWhileItsPlacementIsVerified(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	hold := make(chan struct{})
	fc.hold, fc.verifying = hold, make(chan struct{}, 1)
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-fc.verifying:
	case <-time.After(10 * time.Second):
		t.Fatal("the placement was never checked")
	}
	x.Stop()
	close(hold)
	if lines, res := drain(t, x); res.Outcome != OutcomeStopped || slices.Contains(lines, "I will fix the failing test.") {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	if left, _ := os.ReadDir(fc.runsDir); len(left) != 0 {
		t.Errorf("the run's socket is left: %v", left)
	}
	next := procLease("harness - " + transcript(t, "done"))
	next.Run = "f2#1"
	x, err = pf.ex.Start(context.Background(), next)
	if err != nil {
		t.Fatalf("a run after a stopped one: %v", err)
	}
	if lines, res := drain(t, x); res.Outcome != OutcomeDone {
		t.Fatalf("a run after a stopped one: %+v; events %q", res, lines)
	}
}

// A research run's Pilot in its org's container reports: its final text is the run's report.
func TestAContainerResearchRunReports(t *testing.T) {
	pf, _ := containerFixture(t, nil)
	l := procLease("harness - " + transcript(t, "done"))
	l.Delivery = tower.DeliveryReport
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if want := (Result{Outcome: OutcomeDone, Report: "Opened the pull request.\nlucy:pr=42", CostMicros: 41200}); res != want {
		t.Fatalf("result %+v, want %+v; events %q", res, want, lines)
	}
}

// One run lives in an org's container at a time, and a run with a checkout needs the run's
// branch, the one its git socket takes a push to.
func TestAContainerHoldsOneRun(t *testing.T) {
	pf, _ := containerFixture(t, nil)
	x, err := pf.ex.Start(context.Background(), procLease("harness-on - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	second := procLease("harness - " + transcript(t, "done"))
	second.Run = "f2#1"
	if _, err := pf.ex.Start(context.Background(), second); !errors.Is(err, ErrContainerBusy) {
		t.Fatalf("a second run in the container: %v, want ErrContainerBusy", err)
	}
	x.Stop()
	drain(t, x)
	withCheckout := procLease("harness - " + transcript(t, "done"))
	withCheckout.Run, withCheckout.Worktree = "f3#1", t.TempDir()
	if _, err := pf.ex.Start(context.Background(), withCheckout); err == nil || !strings.Contains(err.Error(), "needs the run's branch") {
		t.Fatalf("a run with a checkout and no branch: %v", err)
	}
	if _, err := pf.ex.Start(context.Background(), second); err != nil {
		t.Fatalf("a run once the first ended: %v", err)
	}
}

// A run killed after the shim proved its placement but before its session was held has the
// session stopped and closed as soon as it is held: the program never runs to completion, and the
// org's container is released.
func TestAContainerRunKilledBeforeItsSessionIsHeld(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	c := pf.ex.Container
	run := "f1#2"
	if err := c.claim("acme", run); err != nil {
		t.Fatal(err)
	}
	name := processName(run)
	ln, err := pilotio.Listen(filepath.Join(fc.runsDir, name+".io"))
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cp := &containerProc{c: c, org: "acme", run: run, name: name, ln: ln, ctx: context.Background(),
		stdin: stdin, stdinW: stdinW, done: make(chan struct{})}
	type shimEnd struct {
		code int
		err  error
	}
	ended := make(chan shimEnd, 1)
	go func() {
		conn, err := net.Dial("unix", filepath.Join(fc.runsDir, name+".io"))
		if err != nil {
			ended <- shimEnd{err: err}
			return
		}
		token := berthtest.PlacementToken("acme", name, time.Now(), nil)
		code, err := pilotio.RunShim(context.Background(), conn, token, []string{"sleep", "30"}, []string{"PATH=" + os.Getenv("PATH")})
		ended <- shimEnd{code, err}
	}()
	sess, err := ln.Accept(context.Background(), cp.verify)
	if err != nil {
		t.Fatalf("the shim's placement: %v", err)
	}
	if err := cp.kill(); err != nil {
		t.Fatal(err)
	}
	cp.hold(sess)
	cp.mu.Lock()
	held := cp.sess
	cp.mu.Unlock()
	if held != sess {
		t.Fatal("the session was not held")
	}
	waited := make(chan struct{})
	go func() { _, _ = sess.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the killed run's session did not end")
	}
	if _, err := sess.Stdout().Read(make([]byte, 1)); err == nil {
		t.Error("the killed run's session is not closed")
	}
	select {
	case e := <-ended:
		if e.err == nil && e.code == 0 {
			t.Errorf("the program ran to completion: %+v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the shim did not end its program")
	}
	close(cp.done)
	_ = cp.wait(slog.Default(), "")
	fc.mu.Lock()
	stopped := slices.Contains(fc.stopped, name)
	fc.mu.Unlock()
	if !stopped {
		t.Errorf("the process was not removed: %v", fc.stopped)
	}
	if err := c.claim("acme", "f2#1"); err != nil {
		t.Fatalf("the org's container was not released: %v", err)
	}
}

// containerHelper is the test binary as lucy in the container and on the host: pilot-checkout
// (with the Pilot's work done in the checkout first when LUCY_TEST_PILOT_WORK says so),
// git-relay, and git-limit. It reports whether os.Args named one of them.
func containerHelper() bool {
	if len(os.Args) < 2 {
		return false
	}
	switch os.Args[1] {
	case gitsock.LimitCommand:
		os.Stderr.WriteString(gitsock.ExecLimited(os.Args[2:]).Error() + "\n")
		os.Exit(2)
	case "git-relay":
		if len(os.Args) != 4 || gitsock.Relay(os.Args[2], os.Args[3], os.Stdin, os.Stdout) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case gitsock.CheckoutCommand:
		i := slices.Index(os.Args, "--")
		if i != 6 || os.Args[2] != "--git" || os.Args[4] != "--dir" {
			os.Exit(2)
		}
		exe, err := os.Executable()
		if err != nil {
			os.Exit(1)
		}
		dir := os.Args[5]
		if err := gitsock.Checkout(context.Background(), exe, os.Args[3], dir, os.Stderr); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		if err := pilotWork(dir, os.Getenv("LUCY_TEST_PILOT_WORK")); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		argv := os.Args[i+1:]
		if err := os.Chdir(dir); err != nil {
			os.Exit(1)
		}
		os.Stderr.WriteString(syscall.Exec(argv[0], argv, os.Environ()).Error() + "\n")
		os.Exit(1)
	}
	return false
}

// pilotWork is the Pilot's work in its checkout, as a test names it: "" none, "push" a commit
// pushed to the run's branch, "big:<n>" a commit with an n-byte file pushed, "gone:<n>" a commit
// with an n-byte file and a later one that deletes it, both pushed, "orphan" a commit with no
// parent, not on the base, pushed to the run's branch.
func pilotWork(dir, work string) error {
	if work == "" {
		return nil
	}
	git := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Stderr = dir, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("git %s: %w", args[0], err)
		}
		return nil
	}
	commit := func() error {
		if err := git("add", "-A"); err != nil {
			return err
		}
		return git("commit", "--quiet", "-m", "the Pilot's work")
	}
	if work == "orphan" {
		if err := git("checkout", "--quiet", "--orphan", "elsewhere"); err != nil {
			return err
		}
	}
	name, body := "work.txt", []byte("the Pilot's work\n")
	n, big := strings.CutPrefix(work, "big:")
	n, gone := strings.CutPrefix(n, "gone:")
	if big || gone {
		size, err := strconv.Atoi(n)
		if err != nil {
			return err
		}
		name, body = "big.bin", make([]byte, size)
	}
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
		return err
	}
	if err := commit(); err != nil {
		return err
	}
	if gone {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return err
		}
		if err := commit(); err != nil {
			return err
		}
	}
	return git("push", "--quiet", "origin", "HEAD:refs/heads/lucy/f1-2")
}

// containerCheckoutRun runs a harness run with a checkout in a fake org container: its work tree on
// the host is a repository at the base on the run's branch, with a bare remote; the Pilot's work is
// as pilotWork says; the Runway's checks are checks, and the push gate clears what it is asked.
type checkoutRun struct {
	res                         Result
	lines                       []string
	slot, base, remote, workdir string
	fc                          *fakeContainer
	pusher                      *fakePusher
}

func containerCheckoutRun(t *testing.T, work string, maxBlob int64, checks *fakeChecks) (r checkoutRun) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	if runtime.GOOS == "darwin" {
		t.Skip("the git socket refuses pushes where it cannot bound git's memory")
	}
	pf, fc := containerFixture(t, nil)
	r.fc = fc
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r.remote = filepath.Join(t.TempDir(), "remote.git")
	gitIn(t, filepath.Dir(r.remote), "init", "--quiet", "--bare", r.remote)
	r.slot = t.TempDir()
	pf.ex.prepare = func(dir string) error {
		gitIn(t, dir, "init", "--quiet", "--initial-branch=lucy/f1-2")
		if err := os.WriteFile(filepath.Join(dir, "ok.txt"), []byte("ok\n"), 0o600); err != nil {
			return err
		}
		gitIn(t, dir, "add", "-A")
		gitIn(t, dir, "commit", "--quiet", "-m", "the base")
		r.base = gitIn(t, dir, "rev-parse", "HEAD")
		gitIn(t, dir, "remote", "add", "origin", r.remote)
		return nil
	}
	pf.ex.Checks = checks
	r.pusher = &fakePusher{cleared: true, branch: "lucy/f1-2"}
	pf.ex.Pusher = r.pusher
	r.workdir = t.TempDir() // the container's working directory
	c := pf.ex.Container
	c.Shim, c.Work, c.Lucy, c.maxBlob = []string{exe}, r.workdir, exe, maxBlob
	fc.env = map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "pilot", "GIT_AUTHOR_EMAIL": "pilot@localhost",
		"GIT_COMMITTER_NAME": "pilot", "GIT_COMMITTER_EMAIL": "pilot@localhost", "LUCY_TEST_PILOT_WORK": work}
	tp, err := filepath.Abs(filepath.Join("testdata", "fix-once.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	l := procLease("harness - " + tp)
	l.Worktree, l.Branch = r.slot, "lucy/f1-2"
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	r.lines, r.res = drain(t, x)
	return r
}

// unbound is a Runway with no checks.
func unbound(t *testing.T) *fakeChecks {
	return &fakeChecks{counter: filepath.Join(t.TempDir(), "runs"), none: true}
}

// A container run's checkout (D16): the Pilot's checkout is made in the container from the run's
// git socket, only after its placement is proven, and holds the base; its pushed commit is taken
// into the run's work tree on the host, cleared by the push gate and pushed from there, as a run on
// the host's. Nothing is left in the runs directory.
func TestAContainerRunsCheckoutComesThroughItsGitSocket(t *testing.T) {
	r := containerCheckoutRun(t, "push", 0, unbound(t))
	res, lines := r.res, r.lines
	name := processName("f1#2")
	if res.Outcome != OutcomeDone || res.Branch != "lucy/f1-2" || res.Commit == "" || res.Commit == r.base {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	if len(r.pusher.asked) != 1 || r.pusher.asked[0] != res.Commit {
		t.Fatalf("the push gate was asked %v", r.pusher.asked)
	}
	if got := gitIn(t, r.remote, "rev-parse", "refs/heads/lucy/f1-2"); got != res.Commit {
		t.Fatalf("the remote's branch is at %s, want the Pilot's commit %s", got, res.Commit)
	}
	if got := gitIn(t, r.slot, "rev-parse", "HEAD"); got != res.Commit {
		t.Fatalf("the work tree on the host is at %s, want %s", got, res.Commit)
	}
	if got := gitIn(t, r.remote, "rev-parse", res.Commit+"^"); got != r.base {
		t.Fatalf("the Pilot's commit's parent is %s, want the base %s", got, r.base)
	}
	if files := gitIn(t, r.remote, "show", "--format=", "--name-only", res.Commit); files != "work.txt" {
		t.Fatalf("the Pilot's commit holds %q", files)
	}
	joined := strings.Join(lines, "|")
	for _, want := range []string{"took the Pilot's commit " + res.Commit, "no lucy-check binding", "pushed " + res.Commit + " to lucy/f1-2"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %q in the events %q", want, lines)
		}
	}
	spec := r.fc.started[0]
	checkout := filepath.Join(r.workdir, name+"-2")
	if i := slices.Index(spec.Argv, gitsock.CheckoutCommand); i < 0 || spec.Argv[i+1] != "--git" || spec.Argv[i+2] != "/run/berth-mounts/lucy/"+name+".git" ||
		spec.Argv[i+3] != "--dir" || spec.Argv[i+4] != checkout {
		t.Fatalf("the process: %+v", spec.Argv)
	}
	if url := gitIn(t, checkout, "remote", "get-url", "origin"); !strings.HasPrefix(url, "ext::") {
		t.Fatalf("the checkout's origin is %q, not the git socket", url)
	}
	if left, _ := os.ReadDir(r.fc.runsDir); len(left) != 0 {
		t.Fatalf("the runs directory holds %v after the run", left)
	}
}

// A container run's checks never run on the host, where they would run the Pilot's code as the
// daemon's user: with a Runway that binds checks, the run stops for the owner once the Pilot's
// commit is taken, no stage runs and nothing is pushed.
func TestAContainerRunsChecksDoNotRunOnTheHost(t *testing.T) {
	checks := &fakeChecks{counter: filepath.Join(t.TempDir(), "runs"), passAfter: 1}
	r := containerCheckoutRun(t, "push", 0, checks)
	if r.res.Outcome != OutcomeNeedsOwner || r.res.Need != NeedChecksUnavailable || !strings.Contains(r.res.Reason, "run in its org's container") {
		t.Fatalf("result %+v; events %q", r.res, r.lines)
	}
	if n := runs(t, checks.counter); n != 0 {
		t.Fatalf("a check stage ran %d times on the host", n)
	}
	if len(r.pusher.asked) != 0 {
		t.Fatalf("the push gate was asked %v", r.pusher.asked)
	}
	if refs := gitIn(t, r.remote, "for-each-ref"); refs != "" {
		t.Fatalf("the remote got %q", refs)
	}
}

// heldOffTheHost is a container run whose Pilot's push never reaches the run's work tree on the
// host: the run stops for the owner with why, nothing is pushed, and the work tree stays at the base.
func heldOffTheHost(t *testing.T, r checkoutRun, why string) {
	t.Helper()
	if r.res.Outcome != OutcomeNeedsOwner || r.res.Need != NeedPush || !strings.Contains(r.res.Reason, why) {
		t.Fatalf("result %+v; events %q", r.res, r.lines)
	}
	if got := gitIn(t, r.slot, "rev-parse", "HEAD"); got != r.base {
		t.Fatalf("the work tree on the host moved to %s", got)
	}
	if refs := gitIn(t, r.remote, "for-each-ref"); refs != "" {
		t.Fatalf("the remote got %q", refs)
	}
}

// A pushed commit with a file over MaxBlob never reaches the run's work tree on the host.
func TestAContainerRunsTooLargeCommitIsHeld(t *testing.T) {
	heldOffTheHost(t, containerCheckoutRun(t, "big:4096", 1024, unbound(t)), "over the 1024 a file may hold")
}

// A file over MaxBlob that a later commit deletes is held all the same: every commit since the base
// is checked, not only the last one's tree.
func TestAContainerRunsDeletedLargeFileIsHeld(t *testing.T) {
	heldOffTheHost(t, containerCheckoutRun(t, "gone:4096", 1024, unbound(t)), "big.bin is 4096 bytes")
}

// A pushed commit that is not on the run's base is never taken into the work tree on the host.
func TestAContainerRunsCommitOffItsBaseIsHeld(t *testing.T) {
	heldOffTheHost(t, containerCheckoutRun(t, "orphan", 0, unbound(t)), "is not on the run's base")
}
