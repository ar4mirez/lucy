package daemon

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// staleSocket leaves a socket file behind with nothing listening, as a daemon that died does.
func staleSocket(t *testing.T, path string) {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
}

func TestClearStaleSocket(t *testing.T) {
	dir := filepath.Join(shortTempDir(t), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, SocketFile)
	staleSocket(t, sock)
	// While a daemon holds the lock, the socket is its own: refused, and kept.
	lk, err := lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ClearStaleSocket(sock); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("with the lock held: %v", err)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Fatalf("the socket went while the lock was held: %v", err)
	}
	lk.Close()
	if err := ClearStaleSocket(sock); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("the stale socket is still there: %v", err)
	}
	// Anything but a socket is refused and kept.
	if err := os.WriteFile(sock, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ClearStaleSocket(sock); !errors.Is(err, ErrInsecureRuntimeDir) {
		t.Fatalf("a regular file: %v", err)
	}
	if b, _ := os.ReadFile(sock); string(b) != "x" {
		t.Fatal("the regular file was changed")
	}
	// A runtime directory others can read is refused before anything is touched.
	if err := os.Remove(sock); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, sock)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ClearStaleSocket(sock); !errors.Is(err, ErrInsecureRuntimeDir) {
		t.Fatalf("an open runtime dir: %v", err)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Fatal("the socket went from an insecure runtime dir")
	}
}
