//go:build unix

package runner

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	sock := filepath.Join(f.runsDir, strings.TrimPrefix(spec.Argv[3], f.mountDir+"/"))
	env := []string{"PATH=" + os.Getenv("PATH")}
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}
	argv := spec.Argv[i+1:]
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

// One run lives in an org's container at a time, and a run with a checkout is refused until lucy
// serves its code through the git socket.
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
	if _, err := pf.ex.Start(context.Background(), withCheckout); !errors.Is(err, ErrContainerCheckout) {
		t.Fatalf("a run with a checkout: %v, want ErrContainerCheckout", err)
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
