//go:build unix

package pilotio

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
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
		code, err := RunShim(context.Background(), c, token, argv, os.Environ())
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
			_, err = RunShim(context.Background(), c, "forged", []string{"touch", marker}, nil)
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
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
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
		_, _ = RunShim(context.Background(), c, "good-token", []string{"true"}, nil)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	s, err := l.Accept(ctx, okToken)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > helloWait/2 {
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

// A background child still holding stdout does not hold back the program's exit.
func TestABackgroundChildDoesNotHoldBackTheExit(t *testing.T) {
	s, _, shimCode, _ := session(t, okToken, "good-token", "sh", "-c", "sleep 30 & echo started; exit 4")
	if s == nil {
		t.Fatal("no session")
	}
	start := time.Now()
	go func() { _, _ = io.Copy(io.Discard, s.Stderr()) }()
	out, _ := io.ReadAll(s.Stdout())
	code, err := s.Wait()
	if string(out) != "started\n" || code != 4 || err != nil {
		t.Fatalf("stdout %q, code %d, %v", out, code, err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the exit took %v behind a background child", d)
	}
	<-shimCode
}
