//go:build unix

package runner

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/gitsock"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
	"github.com/ar4mirez/lucy/internal/peerns"
	"github.com/ar4mirez/lucy/internal/pilotio"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/sandbox/berth/berthtest"
	"github.com/ar4mirez/lucy/internal/tower"
)

// fakeContainer is berth for the container path's tests, for an org with mediated credentials
// (mediated_test.go): the org's state and placement keys come from the fake berth over its API, and a started process runs here, as the real shim (pilotio)
// with the test binary as the harness, dialing the run's I/O socket through the runs directory
// as the container would through its mount. Nothing touches a container.
type fakeContainer struct {
	*berth.Client
	runsDir   string
	mountDir  string
	home      string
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
	for k, v := range spec.Env {
		if berthCredentialVar(k, v) {
			return sandbox.Process{}, fmt.Errorf("berth: %s's credentials are mediated: %s is a credential, which its container isn't given", org, k)
		}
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
		if k == "LUCY_TEST_PILOT_WORK" && checkProcess.MatchString(name) {
			continue // a check process does no Pilot's work
		}
		env = append(env, k+"="+v)
	}
	if _, ok := f.env["HOME"]; !ok {
		env = append(env, "HOME="+f.home)
	}
	for k, v := range spec.Env {
		if rest, ok := strings.CutPrefix(v, f.mountDir+"/"); ok {
			v = filepath.Join(f.runsDir, rest) // a socket under the mount, as the container sees it
		}
		env = append(env, k+"="+v)
	}
	var checkout *pilotio.Checkout
	if i >= 8 && argv[4] == "--checkout-root" && argv[6] == "--checkout-dir" {
		checkout = &pilotio.Checkout{Root: argv[5], Dir: argv[7], NameFrom: PilotCheckoutNameFrom,
			Retain: slices.Contains(argv[8:i], pilotio.RetainCheckoutFlag)}
	}
	argv = argv[i+1:]
	token := berthtest.PlacementToken(org, name, time.Now(), tweak)
	go func() {
		c, err := net.Dial("unix", sock)
		if err != nil {
			return // the run was stopped before its process ran: the run's result says so
		}
		_, _ = pilotio.RunShim(context.Background(), c, token, argv, env, checkout)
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
	if !peerns.Supported {
		t.Skip("container placement needs Linux, where a socket peer's mount namespace can be read")
	}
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
	fc := &fakeContainer{Client: cl, runsDir: runs, mountDir: "/run/berth-mounts/lucy", home: t.TempDir(), tweak: tweak}
	pf.ex.Container = &ContainerPlacement{Provider: fc, RunsDir: runs, MountDir: "/run/berth-mounts/lucy",
		Command: pf.ex.Command}
	return pf, fc
}

// refusedAccept is ContainerPlacement.Accept for a run whose placement is refused, which waits all
// of it out. A run that is to be placed keeps the default, so a slow machine does not fail it.
const refusedAccept = 3 * time.Second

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
	if len(fc.started) != 1 || len(fc.stopped) != 1 || fc.stopped[0] != ProcessName("f1#2") {
		t.Fatalf("started %+v, stopped %v", fc.started, fc.stopped)
	}
	spec := fc.started[0]
	if !spec.Placement || spec.Cwd != "/workspace" || spec.Argv[0] != "lucy" || spec.Argv[3] != "/run/berth-mounts/lucy/"+ProcessName("f1#2")+".io" {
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
	for _, k := range append([]string{"HOME", "TMPDIR", "PATH", "LUCY_RUN_GATEWAY", "ANTHROPIC_UNIX_SOCKET", "ANTHROPIC_BASE_URL"}, pilotio.RunEnvNames...) {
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
	pf.ex.Container.Accept = refusedAccept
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
	pf.ex.Container.Accept = 0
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

// A stopped run with a checkout leaves its shim connected to remove the checkout, but a shim that
// never stops the program has its session closed after checkoutStopWait.
func TestAStoppedCheckoutRunsSilentShimIsDropped(t *testing.T) {
	saved := checkoutStopWait
	checkoutStopWait = 200 * time.Millisecond
	t.Cleanup(func() { checkoutStopWait = saved })
	pf, fc := containerFixture(t, nil)
	run := "f1#3"
	name := ProcessName(run)
	ln, err := pilotio.Listen(filepath.Join(fc.runsDir, name+".io"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cp := &containerProc{c: pf.ex.Container, lease: placedRun{runner: "r1", run: run, org: "acme", fence: 7}, org: "acme", run: run,
		name: name, ln: ln, ctx: context.Background(), git: &containerGit{}, done: make(chan struct{})}
	go func() { // a shim that proves its placement, then neither stops its program nor hangs up
		conn, err := net.Dial("unix", filepath.Join(fc.runsDir, name+".io"))
		if err != nil {
			return
		}
		defer conn.Close()
		token := berthtest.PlacementToken("acme", name, time.Now(), nil)
		hello := binary.BigEndian.AppendUint32([]byte{1}, uint32(len(token)))
		if _, err := conn.Write(append(hello, token...)); err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, conn)
	}()
	sess, err := ln.Accept(context.Background(), cp.verify)
	if err != nil {
		t.Fatalf("the shim's placement: %v", err)
	}
	cp.hold(sess)
	if err := cp.kill(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _, _ = sess.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Fatal("the stopped run's session outlived its bound")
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
	name := ProcessName(run)
	ln, err := pilotio.Listen(filepath.Join(fc.runsDir, name+".io"))
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cp := &containerProc{c: c, lease: placedRun{runner: "r1", run: run, org: "acme", fence: 7}, org: "acme", run: run, name: name, ln: ln, ctx: context.Background(),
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
		code, err := pilotio.RunShim(context.Background(), conn, token, []string{"sleep", "30"}, []string{"PATH=" + os.Getenv("PATH")}, nil)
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

// checkProcess is a check process's name in the container, as containerChecks names it.
var checkProcess = regexp.MustCompile(`-c[0-9]+$`)

// containerHelper is the test binary as lucy in the container and on the host: pilot-checkout
// (with the Pilot's work done in the checkout first when LUCY_TEST_PILOT_WORK says so),
// check-stages, git-relay, and git-limit. It reports whether os.Args named one of them.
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
	case check.StagesCommand:
		if len(os.Args) != 5 || os.Args[2] != "--root" || os.Args[4] != check.FreshFlag {
			os.Exit(2)
		}
		dir, err := os.Getwd()
		if err != nil {
			os.Exit(1)
		}
		err, kept := check.ServeCheck(context.Background(), os.Args[3], dir, check.Scrubbed(os.Environ()), os.Stdin, os.Stdout)
		if kept != nil {
			os.Stderr.WriteString(kept.Error() + "\n")
		}
		if err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	case gitsock.CheckoutCommand:
		if len(os.Args) == 3 && os.Args[2] == gitsock.RelayFlag {
			exe, err := os.Executable()
			if err != nil {
				os.Exit(1)
			}
			fmt.Println(exe)
			os.Exit(0)
		}
		i := slices.Index(os.Args, "--")
		prepared := i == 7 && os.Args[6] == gitsock.PreparedFlag
		if (i != 6 && !prepared) || os.Args[2] != "--git" || os.Args[4] != "--dir" {
			os.Exit(2)
		}
		exe, err := os.Executable()
		if err != nil {
			os.Exit(1)
		}
		dir := os.Args[5]
		clone := gitsock.Checkout
		if prepared {
			clone = gitsock.CheckoutPrepared
		}
		if err := clone(context.Background(), exe, os.Args[3], dir, os.Stderr); err != nil {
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
// parent, not on the base, pushed to the run's branch, "plant" as "push" after planting files in
// the container's home, temporary directory and caches (plantedFiles), "dirty" as "push" with a
// change left uncommitted, "unsent" as "push" with a later commit not pushed, "broken" as "push"
// with the checkout's HEAD then damaged.
func pilotWork(dir, work string) error {
	if work == "" {
		return nil
	}
	if work == "plant" {
		for _, f := range plantedFiles(os.Getenv("HOME"), os.Getenv("TMPDIR")) {
			if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(f, []byte("GOFLAGS=-toolexec=/bin/false\n"), 0o600); err != nil {
				return err
			}
		}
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
	if err := git("push", "--quiet", "origin", "HEAD:refs/heads/lucy/f1-2"); err != nil {
		return err
	}
	switch work {
	case "dirty", "unsent":
		if err := os.WriteFile(filepath.Join(dir, "later.txt"), []byte("later\n"), 0o600); err != nil {
			return err
		}
		if work == "unsent" {
			return commit()
		}
	case "broken":
		return os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("damaged\n"), 0o600)
	}
	return nil
}

// plantedFiles are the files a Pilot plants, with "plant" work, in its container's home and temporary
// directory tmp, and in the caches under its home: among them a Go environment file that would
// change how every go command builds.
func plantedFiles(home, tmp string) []string {
	return []string{
		filepath.Join(home, "planted"),
		filepath.Join(home, ".config", "go", "env"),
		filepath.Join(home, ".cache", "go-build", "planted"),
		filepath.Join(home, "go", "pkg", "mod", "planted"),
		filepath.Join(tmp, "planted"),
	}
}

// containerCheckoutRun runs a harness run with a checkout in a fake org container: its work tree on
// the host is a repository at the base on the run's branch, with a bare remote; the Pilot's work is
// as pilotWork says; the Runway's checks are checks, and the push gate clears what it is asked.
type checkoutRun struct {
	res                         Result
	lines                       []string
	slot, base, remote, workdir string
	home, tmp                   string // the container's, with "plant" work
	fc                          *fakeContainer
	pusher                      *fakePusher
}

func containerCheckoutRun(t *testing.T, work string, maxBlob int64, checks *fakeChecks) (r checkoutRun) {
	t.Helper()
	return boundedCheckoutRun(t, work, maxBlob, checks, resourcepolicy.Session{}, filepath.Join("testdata", "fix-once.jsonl"))
}

// boundedCheckoutRun is containerCheckoutRun with session's limits and the harness's transcript.
func boundedCheckoutRun(t *testing.T, work string, maxBlob int64, checks *fakeChecks, session resourcepolicy.Session, transcript string) (r checkoutRun) {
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
	checks.scratch = pf.root
	pf.ex.Checks = checks
	r.pusher = &fakePusher{cleared: true, branch: "lucy/f1-2"}
	pf.ex.Pusher = r.pusher
	servePushFixture(t, pf.ex, r.pusher, r.remote)
	r.workdir = t.TempDir() // the container's working directory
	c := pf.ex.Container
	c.Shim, c.Work, c.Lucy, c.maxBlob = []string{exe}, r.workdir, exe, maxBlob
	fc.env = map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "pilot", "GIT_AUTHOR_EMAIL": "pilot@localhost",
		"GIT_COMMITTER_NAME": "pilot", "GIT_COMMITTER_EMAIL": "pilot@localhost", "LUCY_TEST_PILOT_WORK": work}
	if work == "plant" { // the container's own home and temporary directory, every process's
		r.home, r.tmp = t.TempDir(), t.TempDir()
		fc.env["HOME"], fc.env["TMPDIR"] = r.home, r.tmp
	}
	tp, err := filepath.Abs(transcript)
	if err != nil {
		t.Fatal(err)
	}
	l := procLease("harness - " + tp)
	l.Worktree, l.Branch, l.Policy.Session = r.slot, "lucy/f1-2", session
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
	name := ProcessName("f1#2")
	if res.Outcome != OutcomeDone || res.Branch != "lucy/f1-2" || res.Commit == "" || res.Commit == r.base {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	if len(r.pusher.asked) != 1 || r.pusher.asked[0] != res.Commit {
		t.Fatalf("the push gate was asked %v", r.pusher.asked)
	}
	// The host sent the token to its gateway. Container commands, including the Pilot and
	// its checks, received only their ordinary socket paths.
	for _, proc := range r.fc.started {
		for _, arg := range proc.Argv {
			if strings.Contains(arg, r.pusher.push.Capability) {
				t.Fatal("a container argument carried the push capability")
			}
		}
		for _, value := range proc.Env {
			if strings.Contains(value, r.pusher.push.Capability) {
				t.Fatal("a container environment carried the push capability")
			}
		}
	}
	if strings.Contains(strings.Join(r.lines, "\n"), r.pusher.push.Capability) {
		t.Fatal("the Pilot's transcript carried the push capability")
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
	// The Pilot's directory starts with its Runway's prefix, which the container leaves be.
	checkout := filepath.Join(r.workdir, runDirName()+"-2")
	if i := slices.Index(spec.Argv, gitsock.CheckoutCommand); i < 0 || spec.Argv[i+1] != "--git" || spec.Argv[i+2] != "/run/berth-mounts/lucy/"+name+".git" ||
		spec.Argv[i+3] != "--dir" || spec.Argv[i+4] != checkout {
		t.Fatalf("the process: %+v", spec.Argv)
	}
	if _, err := os.Lstat(checkout); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the Pilot's checkout is still present after the push and run exit: %v", err)
	}
	if left, _ := os.ReadDir(r.fc.runsDir); len(left) != 0 {
		t.Fatalf("the runs directory holds %v after the run", left)
	}
}

// runDirName is what the directories of the fixture's run start with in the container.
func runDirName() string {
	l := procLease("")
	return checkoutName(l.Org, l.Project, "f1#2")
}

// whereScript writes, on a line of its own each time, where the stage runs, the commit there, and
// the check exports in the runs' scratch directories under $2.
const whereScript = `printf '%s %s' "$(pwd -P)" "$(git rev-parse HEAD)" >> "$1"; ` +
	`for d in "$2"/run-*/*-c[0-9]*; do [ -e "$d" ] && printf ' %s' "$(basename "$d")" >> "$1"; done; echo >> "$1"`

// wherever is a Runway's checks whose one stage writes where it runs (whereScript), failing the
// first time and passing after.
func wherever(t *testing.T) *fakeChecks {
	return &fakeChecks{counter: filepath.Join(t.TempDir(), "where"), script: whereScript + `; [ "$(wc -l < "$1")" -ge 2 ]`}
}

// stageRun is one run of whereScript: where, at which commit, and the check exports on the host.
type stageRun struct {
	dir, commit string
	exports     []string
}

// ranIn returns the runs of whereScript, in order.
func ranIn(t *testing.T, checks *fakeChecks) []stageRun {
	t.Helper()
	b, err := os.ReadFile(checks.counter)
	if err != nil {
		return nil
	}
	var runs []stageRun
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) < 2 {
			t.Fatalf("a stage wrote %q", line)
		}
		runs = append(runs, stageRun{dir: f[0], commit: f[1], exports: f[2:]})
	}
	return runs
}

// gone fails t if any of dirs is still there.
func gone(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the check's checkout %s is still there (%v)", dir, err)
		}
	}
}

// A container run's checks run in its org's container, never on the host, where they would run the
// Pilot's code as the daemon's user (D16): each time, a placed process of their own works in a
// fresh checkout of the commit taken, served by a git socket that serves fetch only. A failure goes
// back to the Pilot as a fix round, as on the host; once the checks pass, the commit is pushed.
func TestAContainerRunsChecksRunInItsContainer(t *testing.T) {
	checks := wherever(t)
	r := containerCheckoutRun(t, "push", 0, checks)
	if r.res.Outcome != OutcomeDone || r.res.Commit == "" || len(r.pusher.asked) != 1 {
		t.Fatalf("result %+v, push gate asked %v; events %q", r.res, r.pusher.asked, r.lines)
	}
	workdir, err := filepath.EvalSymlinks(r.workdir)
	if err != nil {
		t.Fatal(err)
	}
	name := runDirName()
	want := []string{filepath.Join(workdir, name+"-c1"), filepath.Join(workdir, name+"-c2")}
	runs := ranIn(t, checks)
	if len(runs) != len(want) {
		t.Fatalf("the check stage ran %d times: %+v", len(runs), runs)
	}
	for i, run := range runs {
		if co := filepath.Join(want[i], check.CheckoutDir); run.dir != co {
			t.Fatalf("the check stage ran in %q, want %q (never the host's work tree %s)", run.dir, co, r.slot)
		}
		if run.commit != r.res.Commit {
			t.Fatalf("the check's checkout %s is at %s, want the Pilot's commit %s", run.dir, run.commit, r.res.Commit)
		}
		// Only this check's export is on the host while it runs: an earlier one's is gone.
		// The export on the host is named as the check's process, not its container directory.
		if exp := fmt.Sprintf("%s-c%d", ProcessName("f1#2"), i+1); !slices.Equal(run.exports, []string{exp}) {
			t.Fatalf("the check exports on the host while %s ran: %q, want %q", exp, run.exports, exp)
		}
	}
	gone(t, want...)
	joined := strings.Join(r.lines, "|")
	for _, want := range []string{"lucy check failed (test: exit 1); fix round 1", "lucy check passed (1 stages)"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %q in the events %q", want, r.lines)
		}
	}
	var placed []string
	for _, spec := range r.fc.started {
		if spec.Placement && slices.Contains(spec.Argv, check.StagesCommand) {
			placed = append(placed, spec.Argv[3])
		}
	}
	if len(placed) != 2 || len(r.fc.stopped) != 3 {
		t.Fatalf("check processes %q, stopped %v", placed, r.fc.stopped)
	}
	if left, _ := os.ReadDir(r.fc.runsDir); len(left) != 0 {
		t.Fatalf("the runs directory holds %v after the run", left)
	}
}

// freshScript writes, on a line of its own each time, the check's home, and fails when anything is
// in the check's home, temporary directory or caches when it starts, or when one of them is not in
// the check's own directory. Then it leaves files in its home and temporary directory, and fails the
// first time.
const freshScript = `echo "$HOME" >> "$1"; own=$(dirname "$(pwd -P)"); ` +
	`for d in "$HOME" "$TMPDIR" "$XDG_CACHE_HOME" "$GOCACHE" "$GOMODCACHE" "$XDG_CONFIG_HOME"; do ` +
	`case "$d" in "$own"/*) ;; *) echo "$d is not the check's own"; exit 1;; esac; done; ` +
	`for d in "$HOME" "$TMPDIR" "$XDG_CACHE_HOME"; do [ -z "$(ls -A "$d")" ] || { echo "$d holds $(ls -A "$d")"; exit 1; }; done; ` +
	`for d in "$GOCACHE" "$GOMODCACHE" "$XDG_CONFIG_HOME"; do [ ! -e "$d" ] || { echo "$d is there"; exit 1; }; done; ` +
	`touch "$HOME/left" "$TMPDIR/left"; [ "$(wc -l < "$1")" -ge 2 ]`

// A container run's checks never read what its Pilot planted in the container's home, temporary
// directory or caches, or what an earlier check left: each check process gets its own, new and
// empty, in its own directory beside its checkout, removed with it.
func TestAContainerRunsChecksGetFreshDirectories(t *testing.T) {
	checks := &fakeChecks{counter: filepath.Join(t.TempDir(), "homes"), script: freshScript}
	r := containerCheckoutRun(t, "plant", 0, checks)
	if r.res.Outcome != OutcomeDone || r.res.Commit == "" {
		t.Fatalf("result %+v; events %q", r.res, r.lines)
	}
	workdir, err := filepath.EvalSymlinks(r.workdir)
	if err != nil {
		t.Fatal(err)
	}
	name := runDirName()
	want := []string{filepath.Join(workdir, name+"-c1"), filepath.Join(workdir, name+"-c2")}
	b, err := os.ReadFile(checks.counter)
	if err != nil {
		t.Fatal(err)
	}
	homes := strings.Fields(string(b))
	if len(homes) != len(want) {
		t.Fatalf("the check stage ran with homes %q", homes)
	}
	for i, home := range homes {
		if home != filepath.Join(want[i], "home") {
			t.Fatalf("a check's home is %q, want %q", home, filepath.Join(want[i], "home"))
		}
	}
	gone(t, want...)
	for _, f := range plantedFiles(r.home, r.tmp) {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("the Pilot's planted %s is not there to be ignored: %v", f, err)
		}
	}
}

// A validation run on a runner that places real work in containers runs the bot's head's checks in
// the org's container, which holds that run alone meanwhile, and never on the host.
func TestAContainerValidationRunsChecksInItsContainer(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	pf, fc := containerFixture(t, nil)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	workdir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := pf.ex.Container
	c.Shim, c.Work, c.Lucy = []string{exe}, workdir, exe
	fc.env = map[string]string{"GIT_CONFIG_NOSYSTEM": "1"}
	wt := t.TempDir()
	gitIn(t, wt, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(wt, "go.sum"), []byte("bumped\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "--quiet", "-m", "bump a dependency")
	head := gitIn(t, wt, "rev-parse", "HEAD")
	checks := &fakeChecks{counter: filepath.Join(t.TempDir(), "where"), script: whereScript, scratch: pf.root}
	prover := &fakeProver{cleared: true}
	pf.ex.Checks, pf.ex.Prover = checks, prover
	l := procLease("validate")
	l.Delivery, l.Head, l.PullRequest, l.Worktree = tower.DeliveryValidate, head, 7, wt
	x, err := pf.ex.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	other := procLease("harness - " + transcript(t, "done"))
	other.Run = "f9#1"
	if _, err := pf.ex.Start(context.Background(), other); !errors.Is(err, ErrContainerBusy) {
		t.Fatalf("another run while the validation run holds the container: %v", err)
	}
	lines, res := drain(t, x)
	if res != (Result{Outcome: OutcomeDone, Commit: head}) || len(prover.asked) != 1 {
		t.Fatalf("result %+v, proofs asked %v; events %q", res, prover.asked, lines)
	}
	want := filepath.Join(workdir, runDirName()+"-c1")
	if runs := ranIn(t, checks); len(runs) != 1 || runs[0].dir != filepath.Join(want, check.CheckoutDir) || runs[0].commit != head {
		t.Fatalf("the check stage ran %+v, want once in %q at %s", runs, filepath.Join(want, check.CheckoutDir), head)
	}
	gone(t, want)
	if err := c.claim("acme", "f9#1"); err != nil {
		t.Fatalf("the container was not released: %v", err)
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

// fakePlacer is the daemon's runner.placed for the container path's tests: it records what it is
// asked and verifies the token as the daemon would, against the fake berth, or refuses everything.
type fakePlacer struct {
	c      *ContainerPlacement
	refuse bool
	// goal and worktree are what a proven probe is answered with.
	goal, worktree string
	mu             sync.Mutex
	asked          []string
}

func (p *fakePlacer) Placed(ctx context.Context, runner, run string, fence int64, process, token string) (string, string, error) {
	p.mu.Lock()
	p.asked = append(p.asked, fmt.Sprintf("%s %s %d %s", runner, run, fence, process))
	p.mu.Unlock()
	if p.refuse {
		return "", "", ErrPlacementProof
	}
	local := &ContainerPlacement{Provider: p.c.Provider}
	var container string
	if err := local.verifier(ctx, placedRun{org: "acme"}, process, func(c, _ string) { container = c })(token); err != nil {
		return "", "", err
	}
	return container, "lcap_test", nil
}

// Probed is the daemon's runner.placed for the run's probe: the same verification, and the goal and
// the worktree a deferred lease withholds, which it releases only to a placement it verified.
func (p *fakePlacer) Probed(ctx context.Context, runner, run string, fence int64, token string) (Released, error) {
	p.mu.Lock()
	p.asked = append(p.asked, fmt.Sprintf("%s %s %d %s", runner, run, fence, ProbeName(run)))
	p.mu.Unlock()
	if p.refuse {
		return Released{}, ErrPlacementProof
	}
	local := &ContainerPlacement{Provider: p.c.Provider}
	var container string
	if err := local.verifier(ctx, placedRun{org: "acme"}, ProbeName(run), func(c, _ string) { container = c })(token); err != nil {
		return Released{}, err
	}
	return p.released(container), nil
}

func (p *fakePlacer) released(container string) Released {
	rel := Released{Container: container, Goal: p.goal}
	if p.worktree != "" {
		rel.Worktree, rel.Branch, rel.WorktreeState = p.worktree, "lucy/"+p.worktree, WorktreePreparing
	}
	return rel
}

// With a Placer, the runner proves each process's placement through the daemon (runner.placed,
// D16), naming the run's lease, and a refusal there starts nothing.
func TestAContainerRunIsPlacedThroughTheDaemon(t *testing.T) {
	pf, _ := containerFixture(t, nil)
	p := &fakePlacer{c: pf.ex.Container}
	pf.ex.Container.Placer = p
	x, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	want := "r1 f1#2 7 " + ProcessName("f1#2")
	if res.Outcome != OutcomeDone || len(p.asked) != 1 || p.asked[0] != want ||
		!slices.Contains(lines, "lucy: the run's Pilot is placed in its org's container test-container-acme") {
		t.Fatalf("result %+v, asked %q; events %q", res, p.asked, lines)
	}
	pe := x.(*processExecution)
	if pe.capability != "lcap_test" {
		t.Fatalf("the run's capability from its placement: %q", pe.capability)
	}

	pf2, _ := containerFixture(t, nil)
	pf2.ex.Container.Placer = &fakePlacer{c: pf2.ex.Container, refuse: true}
	pf2.ex.Container.Accept = refusedAccept
	x2, err := pf2.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines2, res2 := drain(t, x2)
	if res2.Outcome != OutcomeFailed || !strings.Contains(res2.Reason, "did not prove its placement") || slices.Contains(lines2, "I will fix the failing test.") {
		t.Fatalf("result %+v; events %q", res2, lines2)
	}
}

// A container run's gateway (LUCY-CRED-003, D16): its socket is in the runs directory, named to the
// Pilot by its path in the container, and served only once the Pilot's placement is proven, only
// to the Pilot's own mount namespace. It forwards to the org's gateway with the capability the
// Pilot's placement gave the run, and drops any the Pilot sent.
func TestAContainerRunsGatewayCarriesItsPlacementsCapability(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	gwDir, err := os.MkdirTemp("", "gw") // short: a Unix socket's path is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(gwDir) }) // a temp dir this test made
	upstream, err := net.Listen("unix", filepath.Join(gwDir, "acme.sock"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" "+r.Header.Get("X-Lucy-Capability"))
		mu.Unlock()
		_, _ = io.WriteString(w, "from the org's gateway")
	}), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(upstream) }()
	t.Cleanup(func() { _ = srv.Close() })
	pf.ex.GatewayDir = gwDir
	pf.ex.Container.Placer = &fakePlacer{c: pf.ex.Container}
	out := filepath.Join(t.TempDir(), "gateway")
	fc.env = map[string]string{"LUCY_TEST_GW_OUT": out}
	x, err := pf.ex.Start(context.Background(), procLease("harness-gw - "+transcript(t, "done")))
	if err != nil {
		t.Fatal(err)
	}
	lines, res := drain(t, x)
	if res.Outcome != OutcomeDone {
		t.Fatalf("result %+v; events %q", res, lines)
	}
	name := ProcessName("f1#2")
	if got := fc.started[0].Env["LUCY_RUN_GATEWAY"]; got != "/run/berth-mounts/lucy/"+name+".gw" {
		t.Fatalf("the Pilot's gateway is named %q", got)
	}
	// Its harness reaches the model over that socket, and is given no key or login.
	spec := fc.started[0]
	for k, want := range map[string]string{
		"ANTHROPIC_UNIX_SOCKET": "/run/berth-mounts/lucy/" + name + ".gw", "ANTHROPIC_BASE_URL": "http://gateway/models",
	} {
		if got := spec.Env[k]; got != want {
			t.Errorf("%s is %q, want %q", k, got, want)
		}
	}
	for k := range spec.Env {
		if strings.Contains(k, "TOKEN") || strings.Contains(k, "KEY") || strings.Contains(k, "AUTH") {
			t.Errorf("the container's process is given %s", k)
		}
	}
	if !slices.Contains(spec.Argv, claudecode.GatewaySettings) {
		t.Errorf("the harness is not started with its gateway settings: %q", spec.Argv)
	}
	b, err := os.ReadFile(out)
	if err != nil || string(b) != "200 from the org's gateway" {
		t.Fatalf("the Pilot's gateway call: %q, %v", b, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "/github/repos/acme/web lcap_test" {
		t.Fatalf("the org's gateway saw %q", seen)
	}
	if left, _ := os.ReadDir(fc.runsDir); len(left) != 0 {
		t.Fatalf("the runs directory holds %v after the run", left)
	}
}

// Where a socket peer's mount namespace cannot be read (anywhere but Linux), container placement
// is refused before anything starts.
func TestContainerPlacementNeedsLinux(t *testing.T) {
	if peerns.Supported {
		t.Skip("this host reads a socket peer's mount namespace")
	}
	pf := newProc(t)
	pf.ex.Harness = claudecode.Adapter{}
	pf.ex.Container = &ContainerPlacement{RunsDir: t.TempDir(), MountDir: "/run/berth-mounts/lucy"}
	if _, err := pf.ex.Start(context.Background(), procLease("harness - "+transcript(t, "done"))); !errors.Is(err, ErrContainerUnsupported) {
		t.Fatalf("a container run here: %v, want ErrContainerUnsupported", err)
	}
	if left := scratchLeft(t, pf.root); len(left) != 0 {
		t.Fatalf("scratch left: %v", left)
	}
}

// A run leased with no goal and no worktree (Lease.Deferred) proves its placement before anything
// that holds them is started: the runner starts a probe in the org's container, which proves its
// placement through the daemon as the Pilot's shim does, and takes the goal and the worktree the
// daemon answers it with. A placement the daemon refuses, or a token forged for another org,
// gets none, and no Pilot starts.
func TestADeferredContainerRunIsPlacedBeforeItsGoalIsKnown(t *testing.T) {
	pf, fc := containerFixture(t, nil)
	p := &fakePlacer{c: pf.ex.Container, goal: "harness - " + transcript(t, "done"), worktree: "slot-1"}
	pf.ex.Container.Placer = p
	l := procLease("")
	l.Deferred = true
	got, err := pf.ex.Place(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	if got.Deferred || got.Goal != p.goal || got.Worktree != "slot-1" || got.Branch != "lucy/slot-1" || got.WorktreeState != WorktreePreparing {
		t.Fatalf("the placed lease: %+v", got)
	}
	if want := "r1 f1#2 7 " + ProbeName("f1#2"); len(p.asked) != 1 || p.asked[0] != want {
		t.Fatalf("asked %q, want %q", p.asked, want)
	}
	if len(fc.started) != 1 || len(fc.stopped) != 1 || fc.stopped[0] != ProbeName("f1#2") {
		t.Fatalf("started %+v, stopped %v", fc.started, fc.stopped)
	}
	spec := fc.started[0]
	if !spec.Placement || spec.Argv[1] != "pilot-io" || !slices.Contains(spec.Argv, pilotio.RunEnvFlag) || len(spec.Env) != 0 || slices.Contains(spec.Argv, p.goal) {
		t.Fatalf("the probe's process: %+v", spec)
	}
	if left, _ := os.ReadDir(fc.runsDir); len(left) != 0 {
		t.Errorf("the probe's socket is left: %v", left)
	}

	// A lease that is not deferred is returned as it is, and nothing is started for it.
	if same, err := pf.ex.Place(context.Background(), procLease("g")); err != nil || same.Goal != "g" || len(fc.started) != 1 {
		t.Fatalf("a lease that is not deferred: %+v, %v", same, err)
	}

	for name, tweak := range map[string]func(map[string]any){
		"another org's container": func(c map[string]any) { c["org"] = "beta" },
		"an expired token":        func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() },
	} {
		pf2, fc2 := containerFixture(t, tweak)
		pf2.ex.Container.Placer = &fakePlacer{c: pf2.ex.Container, goal: "secret goal", worktree: "slot-1"}
		pf2.ex.Container.Accept = refusedAccept
		bad, err := pf2.ex.Place(context.Background(), l)
		if err == nil || !strings.Contains(err.Error(), "did not prove its placement") || bad.Goal != "" || bad.Worktree != "" || !bad.Deferred {
			t.Errorf("%s: %+v, %v", name, bad, err)
		}
		if len(fc2.started) != 1 {
			t.Errorf("%s: started %d processes, want only the probe", name, len(fc2.started))
		}
	}

	pf3, _ := containerFixture(t, nil)
	pf3.ex.Container.Placer = &fakePlacer{c: pf3.ex.Container, refuse: true, goal: "secret goal"}
	pf3.ex.Container.Accept = refusedAccept
	if refused, err := pf3.ex.Place(context.Background(), l); err == nil || refused.Goal != "" {
		t.Fatalf("a refused placement: %+v, %v", refused, err)
	}
}
