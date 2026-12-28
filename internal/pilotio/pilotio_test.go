//go:build unix

package pilotio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// session sets up a run's I/O socket and dials it as the shim would, running argv with the token.
func session(t *testing.T, verify func(string) error, token string, argv ...string) (*Session, chan error, chan int, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "pio") // a short path: a Unix socket's is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) }) // a temp dir this test made
	path := filepath.Join(dir, "run.io")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the socket: %v %v", fi, err)
	}
	shimErr, shimCode := make(chan error, 1), make(chan int, 1)
	go func() {
		c, err := net.Dial("unix", path)
		if err != nil {
			shimErr <- err
			return
		}
		code, err := RunShim(context.Background(), c, token, argv, os.Environ(), nil)
		shimCode <- code
		shimErr <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := l.Accept(ctx, verify)
	if err != nil {
		t.Logf("accept: %v", err)
		return nil, shimErr, shimCode, path
	}
	return s, shimErr, shimCode, path
}

func okToken(tok string) error {
	if tok != "good-token" {
		return errors.New("the token does not verify")
	}
	return nil
}

// The shim starts the program only once its placement verified, and relays its stdin, stdout,
// stderr and exit code; the socket is gone once the session holds.
func TestTheShimRelaysTheProgramsStreams(t *testing.T) {
	s, shimErr, shimCode, path := session(t, okToken, "good-token", "sh", "-c", "cat; echo to-err >&2; exit 3")
	if s == nil {
		t.Fatal("no session")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket is still there once the session holds: %v", err)
	}
	if _, err := io.WriteString(s.Stdin(), "hello from the host\n"); err != nil {
		t.Fatal(err)
	}
	if err := s.Stdin().Close(); err != nil {
		t.Fatal(err)
	}
	errc := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(s.Stderr()); errc <- b }()
	out, _ := io.ReadAll(s.Stdout())
	code, err := s.Wait()
	if string(out) != "hello from the host\n" || string(<-errc) != "to-err\n" || code != 3 || err != nil {
		t.Fatalf("stdout %q, code %d, %v", out, code, err)
	}
	if c, e := <-shimCode, <-shimErr; c != 3 || e != nil {
		t.Fatalf("the shim: %d %v", c, e)
	}
}

// A token that does not verify starts no program: the shim is refused and the host waits on for
// one that does.
func TestARefusedPlacementStartsNothing(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	s, shimErr, _, path := func() (*Session, chan error, chan int, string) {
		dir, err := os.MkdirTemp("", "pio")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) }) // a temp dir this test made
		path := filepath.Join(dir, "run.io")
		l, err := Listen(path)
		if err != nil {
			t.Fatal(err)
		}
		shimErr := make(chan error, 1)
		go func() {
			c, err := net.Dial("unix", path)
			if err != nil {
				shimErr <- err
				return
			}
			_, err = RunShim(context.Background(), c, "forged", []string{"touch", marker}, nil, nil)
			shimErr <- err
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		s, err := l.Accept(ctx, okToken)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("accept with only a forged token: %v", err)
		}
		return s, shimErr, nil, path
	}()
	if s != nil {
		t.Fatal("a forged token got a session")
	}
	if err := <-shimErr; !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "does not verify") {
		t.Fatalf("the shim: %v, want ErrRefused with why", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the program ran without a verified placement: %v", err)
	}
	_ = path
}

// A stop, or the host going away, ends the program; the host sees the shim's exit.
func TestStopAndHangUpEndTheProgram(t *testing.T) {
	s, _, shimCode, _ := session(t, okToken, "good-token", "sleep", "30")
	if s == nil {
		t.Fatal("no session")
	}
	start := time.Now()
	s.Stop()
	code, err := s.Wait()
	if err != nil || code != 128+15 || time.Since(start) > 10*time.Second {
		t.Fatalf("stopped: %d %v after %v", code, err, time.Since(start))
	}
	<-shimCode
	s2, _, shimCode2, _ := session(t, okToken, "good-token", "sleep", "30")
	if s2 == nil {
		t.Fatal("no session")
	}
	start = time.Now()
	_ = s2.Close() // the host goes away
	select {
	case <-shimCode2:
	case <-time.After(10 * time.Second):
		t.Fatal("the program outlived the host's connection")
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("too slow")
	}
}

// Frames over the bound are refused, both ways.
func TestFramesAreBounded(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() { _ = writeFrame(a, kindHello, make([]byte, 10)) }()
	if k, p, err := readFrame(b); err != nil || k != kindHello || len(p) != 10 {
		t.Fatalf("%d %d %v", k, len(p), err)
	}
	if err := writeFrame(io.Discard, kindStdout, make([]byte, MaxFrame+1)); err == nil {
		t.Fatal("an oversized frame was written")
	}
	go func() { _, _ = a.Write([]byte{kindStdout, 0xff, 0xff, 0xff, 0xff}) }()
	if _, _, err := readFrame(b); err == nil {
		t.Fatal("an oversized frame was read")
	}
}

// listen makes a run's I/O socket in a short temp dir this test owns.
func listen(t *testing.T) (*Listener, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "pio")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) }) // a temp dir this test made
	path := filepath.Join(dir, "run.io")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, path
}

// A connection that sends nothing does not hold back the shim behind it, and is closed once the
// shim's session holds.
func TestASilentConnectionDoesNotDelayTheShim(t *testing.T) {
	l, path := listen(t)
	silent, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		c, err := net.Dial("unix", path)
		if err != nil {
			return
		}
		_, _ = RunShim(context.Background(), c, "good-token", []string{"true"}, nil, nil)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	s, err := l.Accept(ctx, okToken)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the shim waited %v behind a silent connection", d)
	}
	if code, err := s.Wait(); code != 0 || err != nil {
		t.Fatalf("the program: %d %v", code, err)
	}
	_ = silent.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := silent.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the silent connection is still open once the session holds: %v", err)
	}
}

// hangUpFirst is a listener whose connections return from the write that completed Ready only once
// hungUp is closed: a host descheduled there while the shim takes Ready, runs its program and ends.
type hangUpFirst struct {
	net.Listener
	hungUp chan struct{}
}

func (l hangUpFirst) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	return hangUpFirstConn{c, l.hungUp}, err
}

type hangUpFirstConn struct {
	net.Conn
	hungUp chan struct{}
}

func (c hangUpFirstConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 && p[0] == kindReady {
		<-c.hungUp
	}
	return n, err
}

// A shim that takes Ready, runs a short program and hangs up before the host goes on still holds
// the session it proved, with its program's output and exit: the host sends nothing after the
// Ready the shim acted on that could fail and refuse it. No other connection would follow it, so
// a refusal here would wait out all of Accept.
func TestAShimThatEndsAsSoonAsItIsReadyHoldsItsSession(t *testing.T) {
	l, path := listen(t)
	hungUp := make(chan struct{})
	l.l = hangUpFirst{l.l, hungUp}
	go func() {
		defer close(hungUp)
		c, err := net.Dial("unix", path)
		if err != nil {
			return
		}
		_, _ = RunShim(context.Background(), c, "good-token", []string{"sh", "-c", "echo placed; exit 3"}, []string{"PATH=" + os.Getenv("PATH")}, nil)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := l.Accept(ctx, okToken)
	if err != nil {
		t.Fatalf("a shim whose placement verified: %v", err)
	}
	var out strings.Builder
	var copies sync.WaitGroup
	copies.Go(func() { _, _ = io.Copy(&out, s.Stdout()) })
	copies.Go(func() { _, _ = io.Copy(io.Discard, s.Stderr()) })
	copies.Wait()
	if code, err := s.Wait(); code != 3 || err != nil || out.String() != "placed\n" {
		t.Fatalf("the program: code %d, %v; output %q", code, err, out.String())
	}
}

// Closing a session whose stderr nobody reads ends Wait.
func TestCloseEndsASessionWithUndrainedOutput(t *testing.T) {
	s, _, _, _ := session(t, okToken, "good-token", "sh", "-c", "echo to-err >&2; echo to-out; exec sleep 30")
	if s == nil {
		t.Fatal("no session")
	}
	out := make([]byte, 1)
	go func() { _, _ = s.Stdout().Read(out) }()
	time.Sleep(300 * time.Millisecond) // the stderr frame reaches the host, where nobody reads it
	_ = s.Close()
	done := make(chan struct{})
	go func() { _, _ = s.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait hung after Close with stderr undrained")
	}
}

// A background child still holding stdout does not hold back the program's exit, and is killed.
func TestABackgroundChildDoesNotHoldBackTheExit(t *testing.T) {
	s, _, shimCode, _ := session(t, okToken, "good-token", "sh", "-c", "sleep 30 & echo $!; exit 4")
	if s == nil {
		t.Fatal("no session")
	}
	start := time.Now()
	go func() { _, _ = io.Copy(io.Discard, s.Stderr()) }()
	out, _ := io.ReadAll(s.Stdout())
	code, err := s.Wait()
	if code != 4 || err != nil {
		t.Fatalf("stdout %q, code %d, %v", out, code, err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the exit took %v behind a background child", d)
	}
	<-shimCode
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("the child's pid: %q", out)
	}
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the background child outlived the program")
		}
	}
}

// A large output written just before the exit reaches a slow host whole, and then the exit.
func TestALargeFinalOutputArrivesWhole(t *testing.T) {
	const n = 5 << 20
	s, _, shimCode, _ := session(t, okToken, "good-token", "sh", "-c", fmt.Sprintf("head -c %d /dev/zero; exit 5", n))
	if s == nil {
		t.Fatal("no session")
	}
	go func() { _, _ = io.Copy(io.Discard, s.Stderr()) }()
	time.Sleep(3 * time.Second) // the host is behind while the program exits
	out, _ := io.ReadAll(s.Stdout())
	code, err := s.Wait()
	if len(out) != n || code != 5 || err != nil {
		t.Fatalf("%d bytes of %d, code %d, %v", len(out), n, code, err)
	}
	if c := <-shimCode; c != 5 {
		t.Fatalf("the shim: %d", c)
	}
}

// A host that stops reading still ends the shim by hanging up, or by a stop.
func TestAHostThatStopsReadingStillEndsTheShim(t *testing.T) {
	for _, hangUp := range []bool{true, false} {
		s, _, shimCode, _ := session(t, okToken, "good-token", "yes")
		if s == nil {
			t.Fatal("no session")
		}
		time.Sleep(300 * time.Millisecond) // the output backs up: nobody reads it
		start := time.Now()
		if hangUp {
			_ = s.Close()
		} else {
			s.Stop()
		}
		select {
		case <-shimCode:
		case <-time.After(stopGrace + 5*time.Second):
			t.Fatalf("hang-up %v: the shim outlived a host that stopped reading", hangUp)
		}
		t.Logf("hang-up %v: the shim ended after %v", hangUp, time.Since(start))
		_ = s.Close()
	}
}

// A program that never reads its stdin, with more than a pipe's worth sent to it, still stops on
// a stop and on a hang-up.
func TestUnreadStdinHoldsUpNeitherStopNorHangUp(t *testing.T) {
	for _, hangUp := range []bool{false, true} {
		s, _, shimCode, _ := session(t, okToken, "good-token", "sleep", "30")
		if s == nil {
			t.Fatal("no session")
		}
		go func() { _, _ = s.Stdin().Write(make([]byte, 1<<20)) }()
		time.Sleep(300 * time.Millisecond) // the program's stdin pipe is full
		start := time.Now()
		if hangUp {
			_ = s.Close()
		} else {
			s.Stop()
			if code, err := s.Wait(); code != 128+15 || err != nil {
				t.Fatalf("stopped: %d %v", code, err)
			}
		}
		select {
		case <-shimCode:
		case <-time.After(5 * time.Second):
			t.Fatalf("hang-up %v: the program outlived it behind unread stdin", hangUp)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("hang-up %v: took %v", hangUp, d)
		}
		_ = s.Close()
	}
}

// TestEscapedChildHelper is not a test: run as the program's child, it leaves the program's
// process group, says so in the file named by PILOTIO_ESCAPE, and holds the output it inherited.
func TestEscapedChildHelper(t *testing.T) {
	path := os.Getenv("PILOTIO_ESCAPE")
	if path == "" {
		t.Skip("a helper process")
	}
	if _, err := syscall.Setsid(); err != nil {
		os.Exit(1)
	}
	_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600)
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

// shimOn runs the shim against the socket at path, with the token the tests verify.
func shimOn(path string, argv []string, env []string) chan int {
	code := make(chan int, 1)
	go func() {
		c, err := net.Dial("unix", path)
		if err != nil {
			code <- -1
			return
		}
		n, _ := RunShim(context.Background(), c, "good-token", argv, env, nil)
		code <- n
	}()
	return code
}

// A descendant that left the program's group and holds its output does not keep the session open:
// once the leader exited and nothing came for the idle bound, the session ends itself.
func TestAnEscapedChildDoesNotHoldTheSession(t *testing.T) {
	l, path := listen(t)
	l.ExitIdle = time.Second
	marker := filepath.Join(t.TempDir(), "escaped")
	t.Cleanup(func() {
		if b, err := os.ReadFile(marker); err == nil {
			if pid, err := strconv.Atoi(string(b)); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	shimCode := shimOn(path, []string{"sh", "-c",
		`"$0" -test.run='^TestEscapedChildHelper$' & while [ ! -s "$1" ]; do sleep 0.05; done; exit 3`,
		os.Args[0], marker}, append(os.Environ(), "PILOTIO_ESCAPE="+marker))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := l.Accept(ctx, okToken)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, s.Stdout()) }()
	go func() { _, _ = io.Copy(io.Discard, s.Stderr()) }()
	select {
	case <-s.LeaderExited():
	case <-time.After(10 * time.Second):
		t.Fatal("no word of the leader's exit")
	}
	if code, ok := s.LeaderCode(); code != 3 || !ok {
		t.Fatalf("the leader: %d %v", code, ok)
	}
	done := make(chan struct{})
	var code int
	go func() { code, err = s.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("an escaped child held the session open")
	}
	if code != 3 || !errors.Is(err, ErrExitIdle) {
		t.Fatalf("wait: %d %v", code, err)
	}
	select {
	case <-shimCode:
	case <-time.After(10 * time.Second):
		t.Fatal("the shim outlived the session")
	}
}

// The idle bound counts only time spent waiting on the shim: a reader that is slow after the
// leader exited, with output still to come, is not ended early.
func TestASlowReaderIsNotEndedForIdleness(t *testing.T) {
	const n = 100 << 10
	l, path := listen(t)
	l.ExitIdle = 500 * time.Millisecond
	shimCode := make(chan int, 1)
	go func() {
		c, err := net.Dial("unix", path)
		if err != nil {
			shimCode <- -1
			return
		}
		_ = c.(*net.UnixConn).SetWriteBuffer(8 << 10) // output backs up in the shim, behind its leader's exit
		code, _ := RunShim(context.Background(), c, "good-token", []string{"sh", "-c", fmt.Sprintf("head -c %d /dev/zero; exit 5", n)}, nil, nil)
		shimCode <- code
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := l.Accept(ctx, okToken)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, s.Stderr()) }()
	time.Sleep(500 * time.Millisecond) // the program writes it all and exits
	got, buf := 0, make([]byte, 32<<10)
	for {
		k, err := s.Stdout().Read(buf)
		got += k
		if err != nil {
			break
		}
		time.Sleep(700 * time.Millisecond) // longer than the idle bound
	}
	code, err := s.Wait()
	if got != n || code != 5 || err != nil {
		t.Fatalf("%d bytes of %d, code %d, %v", got, n, code, err)
	}
	if c := <-shimCode; c != 5 {
		t.Fatalf("the shim: %d", c)
	}
	if _, ok := s.LeaderCode(); !ok {
		t.Fatal("no word of the leader's exit")
	}
}

// A shim whose ctx ends before the host answers its placement starts nothing.
func TestAShimEndedBeforeReadyStartsNothing(t *testing.T) {
	_, path := listen(t) // a host that never answers
	marker := filepath.Join(t.TempDir(), "ran")
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, err = RunShim(ctx, c, "good-token", []string{"touch", marker}, nil, nil)
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("the shim: %v after %v", err, time.Since(start))
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the program ran after the shim was told to stop: %v", err)
	}
}

// Ready carries the run's variables to a shim whose placement verified, and they are its
// program's, over what it had; a variable that is not the run's starts nothing.
func TestReadyCarriesTheRunsVariables(t *testing.T) {
	for name, tc := range map[string]struct {
		env    map[string]string
		code   int
		stdout string
		stderr string
	}{
		"the run's": {env: map[string]string{"LUCY_RUN": "f#1", "LUCY_RUN_GOAL": "read $HOME/a\nand $B"},
			stdout: "f#1|read $HOME/a\nand $B|kept"},
		"another":  {env: map[string]string{"LD_PRELOAD": "x"}, code: 1, stderr: `"LD_PRELOAD", which is not the run's`},
		"no value": {stdout: "old||kept"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "io") // short: a Unix socket's path is limited
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) }) // a temp dir this test made
			path := filepath.Join(dir, "run.io")
			l, err := Listen(path)
			if err != nil {
				t.Fatal(err)
			}
			l.RunEnv = tc.env
			done := make(chan error, 1)
			go func() {
				c, err := net.Dial("unix", path)
				if err == nil {
					_, err = RunShim(context.Background(), c, "good-token",
						[]string{"sh", "-c", `printf '%s|%s|%s' "$LUCY_RUN" "$LUCY_RUN_GOAL" "$KEEP"`},
						[]string{"PATH=" + os.Getenv("PATH"), "LUCY_RUN=old", "KEEP=kept"}, nil)
				}
				done <- err
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			s, err := l.Accept(ctx, okToken)
			if err != nil {
				t.Fatal(err)
			}
			var out, errOut strings.Builder
			var copies sync.WaitGroup
			copies.Go(func() { _, _ = io.Copy(&out, s.Stdout()) })
			copies.Go(func() { _, _ = io.Copy(&errOut, s.Stderr()) })
			_ = s.Stdin().Close()
			copies.Wait()
			code, err := s.Wait()
			if err != nil || code != tc.code || out.String() != tc.stdout || !strings.Contains(errOut.String(), tc.stderr) {
				t.Errorf("code %d, %v; stdout %q; stderr %q", code, err, out.String(), errOut.String())
			}
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
}
