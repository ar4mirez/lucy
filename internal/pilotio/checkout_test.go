//go:build unix

package pilotio

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const pilotCheckout = "lucy-0123456789ab-2"

func TestPilotCheckoutRefusesOtherPaths(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	link := filepath.Join(root, "nested")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, pilotCheckout, "home")
	t.Setenv("HOME", home)
	if _, err := (Checkout{Root: root, Dir: filepath.Dir(home), Name: pilotCheckout}).reserve(nil, func(string) {}); err == nil || !strings.Contains(err.Error(), "home directory") {
		t.Fatalf("reserved the directory holding HOME: %v", err)
	}
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name, root, dir string
	}{
		{"outside the root", root, filepath.Join(outside, pilotCheckout)},
		{"through a symlink", root, filepath.Join(link, pilotCheckout)},
		{"the root itself", filepath.Join(root, pilotCheckout), filepath.Join(root, pilotCheckout)},
		{"another generation", root, filepath.Join(root, "lucy-0123456789ab-1")},
		{"another name", root, filepath.Join(root, "repo")},
		{"the existing checkout name", root, filepath.Join(root, pilotCheckout)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.MkdirAll(tc.dir, 0o700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(tc.dir, "keep")
			if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := (Checkout{Root: tc.root, Dir: tc.dir, Name: pilotCheckout}).reserve(nil, func(string) {}); err == nil {
				t.Fatal("reserved a path that belongs to someone else")
			}
			if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
				t.Fatalf("existing work was touched: %q, %v", b, err)
			}
		})
	}
}

func TestPilotShimRemovesCheckoutAfterExit(t *testing.T) {
	for _, mode := range []string{"done", "failed", "stopped", "forced stop", "disconnected", "replaced"} {
		t.Run(mode, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			dir := filepath.Join(root, pilotCheckout)
			file := filepath.Join(outside, "keep")
			if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			host, child := net.Pipe()
			defer host.Close()
			defer child.Close()
			if err := host.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			shim := make(chan struct{})
			script := `set -e
				ln -s "$1" "$2/out"
				case "$3" in
					'forced stop') trap '' TERM ;;
					replaced) mv "$2" "$2-moved"; ln -s "$1" "$2" ;;
				esac
				echo ready
				case "$3" in
					done|replaced) exit 0 ;; failed) exit 3 ;; *) exec sleep 30 ;; esac`
			go func() {
				defer close(shim)
				_, _ = RunShim(t.Context(), child, "token", []string{"sh", "-c", script, "sh", outside, dir, mode},
					os.Environ(), &Checkout{Root: root, Dir: dir, Name: pilotCheckout})
			}()
			handshake := &conn{c: host, r: bufio.NewReader(host)}
			if kind, _, err := readFrame(handshake.r); err != nil || kind != kindHello {
				t.Fatalf("placement handshake: %d, %v", kind, err)
			}
			if err := handshake.send(kindReady, nil); err != nil {
				t.Fatal(err)
			}
			s := newSession(handshake, ExitIdle)
			var drains sync.WaitGroup
			var stderr []byte
			drains.Go(func() { stderr, _ = io.ReadAll(s.Stderr()) })
			stdout := bufio.NewReader(s.Stdout())
			if got, err := stdout.ReadString('\n'); err != nil || strings.TrimSpace(got) != "ready" {
				t.Fatalf("program did not make its symlink: %q, %v", got, err)
			}
			switch mode {
			case "stopped", "forced stop":
				s.Stop()
			case "disconnected":
				_ = s.Close()
			}
			_, _ = io.Copy(io.Discard, stdout)
			drains.Wait()
			wantCode := map[string]int{"failed": 3, "stopped": 143, "forced stop": 137}[mode]
			if code, err := s.Wait(); mode != "disconnected" && (err != nil || code != wantCode) {
				t.Fatalf("program result: %d, %v", code, err)
			}
			<-shim
			if mode == "replaced" {
				if dest, err := os.Readlink(dir); err != nil || dest != outside {
					t.Fatalf("replacement symlink was touched: %q, %v", dest, err)
				}
				if !strings.Contains(string(stderr), "reserved checkout was replaced") {
					t.Fatalf("the cleanup refusal was not reported: %s", stderr)
				}
			} else if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("checkout survived: %v", err)
			}
			if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
				t.Fatalf("symlink target was touched: %q, %v", b, err)
			}
		})
	}
}

func TestASweepRemovesOnlyEarlierPilotCheckouts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "keep")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(root, "lucy-0123456789ab-1") // a run whose shim was killed before cleanup
	readOnly := filepath.Join(left, "cache")
	if err := os.MkdirAll(readOnly, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(left, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readOnly, 0o500); err != nil { // as Go's module cache leaves its own
		t.Fatal(err)
	}
	kept := map[string]string{}
	for _, name := range []string{"lucy-0123456789ab-c3", "repo", "lucy-0123456789ab"} { // a check's checkout, other work
		kept[name] = filepath.Join(root, name, "keep")
		if err := os.MkdirAll(filepath.Dir(kept[name]), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(kept[name], []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "lucy-fedcba987654-4") // named as a checkout, but a link out of the root
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	var reports []string
	cleanup, err := (Checkout{Root: root, Dir: filepath.Join(root, pilotCheckout), Name: pilotCheckout}).reserve(nil,
		func(s string) { reports = append(reports, s) })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(left); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an earlier run's checkout survived the sweep: %v", err)
	}
	for name, file := range kept {
		if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
			t.Fatalf("%s was touched: %q, %v", name, b, err)
		}
	}
	if dest, err := os.Readlink(link); err != nil || dest != outside {
		t.Fatalf("the link named as a checkout was touched: %q, %v", dest, err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Fatalf("a link's target was touched: %q, %v", b, err)
	}
	got := strings.Join(reports, "")
	if !strings.Contains(got, "removed lucy-0123456789ab-1") || !strings.Contains(got, "lucy-fedcba987654-4 is kept") {
		t.Fatalf("the sweep's report: %q", got)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, pilotCheckout)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the run's own checkout survived its cleanup: %v", err)
	}
}

func TestASlowCleanupDoesNotIdleTheSession(t *testing.T) {
	host, child := net.Pipe()
	defer host.Close()
	defer child.Close()
	s := newSession(&conn{c: host, r: bufio.NewReader(host)}, 200*time.Millisecond)
	shim := &conn{c: child, r: bufio.NewReader(child)}
	go func() {
		_ = sendExit(shim, kindLeaderExit, 0)
		_ = cleanWhileAlive(shim, 20*time.Millisecond, func() error { time.Sleep(time.Second); return nil })
		_ = sendExit(shim, kindExit, 0)
	}()
	var drains sync.WaitGroup
	drains.Go(func() { _, _ = io.Copy(io.Discard, s.Stdout()) })
	drains.Go(func() { _, _ = io.Copy(io.Discard, s.Stderr()) })
	drains.Wait()
	if code, err := s.Wait(); err != nil || code != 0 {
		t.Fatalf("a cleanup longer than the exit idle bound ended the session: %d, %v", code, err)
	}
}

// A retained checkout is removed only on the host's word, given after the shim read its state;
// one that stays survives an ordinary run's sweep.
func TestResourceRetainedCheckoutIsRemovedOnlyOnTheHostsWord(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	const commit = `git init --quiet "$1" && cd "$1" && git -c user.name=t -c user.email=t@localhost commit --quiet --allow-empty -m work`
	for _, tc := range []struct {
		name, script    string
		remove, hangUp  bool
		readable, clean bool
		kept            bool
	}{
		{name: "remove", script: commit, remove: true, readable: true, clean: true},
		{name: "keep", script: commit, readable: true, clean: true, kept: true},
		{name: "dirty", script: commit + " && echo later > later", readable: true, kept: true},
		{name: "state unknown", script: "true", remove: true, kept: true},
		{name: "host gone", script: commit, hangUp: true, readable: true, clean: true, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			name := pilotCheckout + RetainedCheckoutSuffix
			dir := filepath.Join(root, name)
			host, child := net.Pipe()
			defer host.Close()
			shim := make(chan struct{})
			go func() {
				defer close(shim)
				_, _ = RunShim(t.Context(), child, "token", []string{"sh", "-c", tc.script, "sh", dir}, os.Environ(),
					&Checkout{Root: root, Dir: dir, Retain: true, NameFrom: func([]string) (string, error) { return pilotCheckout, nil }})
			}()
			handshake := &conn{c: host, r: bufio.NewReader(host)}
			if kind, _, err := readFrame(handshake.r); err != nil || kind != kindHello {
				t.Fatalf("placement handshake: %d, %v", kind, err)
			}
			if err := handshake.send(kindReady, nil); err != nil {
				t.Fatal(err)
			}
			s := newSession(handshake, ExitIdle)
			var drains sync.WaitGroup
			drains.Go(func() { _, _ = io.Copy(io.Discard, s.Stderr()) })
			_, _ = io.Copy(io.Discard, s.Stdout())
			st, ok := s.Checkout()
			if !ok || (st.Err == "") != tc.readable || st.Clean != tc.clean || (st.Head != "") != tc.readable {
				t.Fatalf("the checkout's state: %+v, %v", st, ok)
			}
			if tc.hangUp {
				_ = s.Close()
			} else if err := s.SettleCheckout(tc.remove); err != nil {
				t.Fatal(err)
			}
			drains.Wait()
			if code, err := s.Wait(); !tc.hangUp && (code != 0 || err != nil) {
				t.Fatalf("the session: %d, %v", code, err)
			}
			<-shim
			if tc.kept {
				ordinary := Checkout{Root: root, Dir: filepath.Join(root, pilotCheckout), Name: pilotCheckout}
				if _, err := ordinary.reserve(nil, func(string) {}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Lstat(dir); tc.kept != (err == nil) {
				t.Fatalf("the checkout: %v, want kept %v", err, tc.kept)
			}
		})
	}
}
