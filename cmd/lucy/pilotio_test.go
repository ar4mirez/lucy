//go:build unix

package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/pilotio"
)

// lucy pilot-io, as berth starts it in a container: it sends the token from BERTH_PLACEMENT_FILE,
// starts the program only once the runner accepts it, relays its streams and exits with its code,
// and keeps BERTH_PLACEMENT_FILE out of the program's environment.
func TestPilotIO(t *testing.T) {
	dir, err := os.MkdirTemp("", "pio")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) }) // a temp dir this test made
	tokenFile := filepath.Join(dir, "placement")
	if err := os.WriteFile(tokenFile, []byte("good-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := func(path string, verify func(string) error) chan string {
		l, err := pilotio.Listen(path)
		if err != nil {
			t.Fatal(err)
		}
		out := make(chan string, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			s, err := l.Accept(ctx, verify)
			if err != nil {
				out <- "refused"
				return
			}
			_ = s.Stdin().Close()
			b, _ := io.ReadAll(s.Stdout())
			out <- string(b)
		}()
		return out
	}
	verify := func(tok string) error {
		if tok != "good-token" {
			return errors.New("the token does not verify")
		}
		return nil
	}
	if code, _, _ := lucy("pilot-io", "--socket", filepath.Join(dir, "x")); code != 2 {
		t.Errorf("no program: exit %d, want 2", code)
	}
	if code, _, errOut := lucy("pilot-io", "--socket", filepath.Join(dir, "x"), "--checkout-root", dir, "--", "true"); code != 2 || !strings.Contains(errOut, "--checkout-dir") {
		t.Errorf("half a checkout: exit %d, %q", code, errOut)
	}
	t.Setenv("BERTH_PLACEMENT_FILE", "")
	if code, _, errOut := lucy("pilot-io", "--socket", filepath.Join(dir, "x"), "--", "true"); code != 126 || !strings.Contains(errOut, "BERTH_PLACEMENT_FILE") {
		t.Errorf("no placement token: exit %d, %q", code, errOut)
	}
	t.Setenv("BERTH_PLACEMENT_FILE", tokenFile)
	out := host(filepath.Join(dir, "a.io"), verify)
	code, _, errOut := lucy("pilot-io", "--socket", filepath.Join(dir, "a.io"), "--run-env", "--", "sh", "-c", `echo "file=${BERTH_PLACEMENT_FILE:-none}"; exit 4`)
	if code != 4 || <-out != "file=none\n" {
		t.Fatalf("a placed run: exit %d, %q", code, errOut)
	}
	refusedOut := host(filepath.Join(dir, "b.io"), func(string) error { return errors.New("another org's container") })
	marker := filepath.Join(dir, "ran")
	code, _, errOut = lucy("pilot-io", "--socket", filepath.Join(dir, "b.io"), "--", "touch", marker)
	if code != 126 || !strings.Contains(errOut, "another org's container") {
		t.Fatalf("a refused placement: exit %d, %q", code, errOut)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) || <-refusedOut != "refused" {
		t.Fatalf("the program ran without a verified placement: %v", err)
	}
}

// A signal to lucy pilot-io, as berth stops a supervised process, ends the program it started.
func TestPilotIOSignalEndsTheProgram(t *testing.T) {
	dir, err := os.MkdirTemp("", "pio")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) }) // a temp dir this test made
	tokenFile := filepath.Join(dir, "placement")
	if err := os.WriteFile(tokenFile, []byte("good-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BERTH_PLACEMENT_FILE", tokenFile)
	path := filepath.Join(dir, "s.io")
	l, err := pilotio.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	pidc := make(chan int, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		s, err := l.Accept(ctx, func(string) error { return nil })
		if err != nil {
			pidc <- 0
			return
		}
		go func() { _, _ = io.Copy(io.Discard, s.Stderr()) }()
		r := bufio.NewReader(s.Stdout())
		line, _ := r.ReadString('\n')
		pid, _ := strconv.Atoi(strings.TrimSpace(line))
		pidc <- pid
		_, _ = io.Copy(io.Discard, r)
	}()
	codec := make(chan int, 1)
	go func() {
		code, _, _ := lucy("pilot-io", "--socket", path, "--", "sh", "-c", "echo $$; exec sleep 30")
		codec <- code
	}()
	pid := <-pidc
	if pid <= 0 {
		t.Fatal("the program did not start")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-codec:
	case <-time.After(10 * time.Second):
		t.Fatal("lucy pilot-io outlived its SIGTERM")
	}
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the program outlived the shim's SIGTERM")
		}
	}
}

// lucy git-relay refuses what is not a socket and a service it serves.
func TestGitRelayArguments(t *testing.T) {
	if code, _, _ := lucy("git-relay"); code != 2 {
		t.Errorf("no arguments: exit %d, want 2", code)
	}
	if code, _, errOut := lucy("git-relay", filepath.Join(t.TempDir(), "x.git"), "git-upload-archive"); code != 1 || !strings.Contains(errOut, "only git-upload-pack and git-receive-pack") {
		t.Errorf("another service: exit %d, %q", code, errOut)
	}
	if code, out, _ := lucy("git-relay", "--help"); code != 0 || !strings.Contains(out, "ext::lucy git-relay") {
		t.Errorf("help: exit %d, %q", code, out)
	}
}

// lucy pilot-checkout needs the git socket, the checkout and the program, and makes nothing
// without them.
func TestPilotCheckoutArguments(t *testing.T) {
	if code, _, _ := lucy("pilot-checkout"); code != 2 {
		t.Errorf("no arguments: exit %d, want 2", code)
	}
	if code, _, _ := lucy("pilot-checkout", "--git", "/run/x.git", "--dir", "/tmp/x"); code != 2 {
		t.Errorf("no program: exit %d, want 2", code)
	}
	dir := t.TempDir()
	if code, _, errOut := lucy("pilot-checkout", "--git", "/run/x.git", "--dir", dir, "--", "true"); code != 1 || !strings.Contains(errOut, "already exists") {
		t.Errorf("an existing checkout: exit %d, %q", code, errOut)
	}
	if code, out, _ := lucy("pilot-checkout", "--help"); code != 0 || !strings.Contains(out, "lucy pilot-checkout --git") {
		t.Errorf("help: exit %d, %q", code, out)
	}
}

// lucy check-stages takes its stages on stdin and --root and --fresh only: without --fresh, as an
// older runner would start it, it runs nothing.
func TestCheckStagesArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"extra"}, {"--root"}, {"--root", "/workspace"}, {"--root", "/workspace", "extra"},
		{"--fresh", "--root", "/workspace"}, {"--root", "/workspace", "--fresh", "extra"}} {
		if code, _, _ := lucy(append([]string{"check-stages"}, args...)...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
	if code, out, _ := lucy("check-stages", "--help"); code != 0 || !strings.Contains(out, "lucy check-stages --root <dir> --fresh") {
		t.Errorf("help: exit %d, %q", code, out)
	}
}
