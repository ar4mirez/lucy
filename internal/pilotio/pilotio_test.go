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
	if err != nil || code == 0 || time.Since(start) > 10*time.Second {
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
