package daemon

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

// shortDir is a fresh directory directly under /tmp: a unix socket path must stay short.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "cs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// serve listens on a socket at path, so the file exists as a socket.
func serve(t *testing.T, path string) {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
}

// clientEnv stands a runtime directory in for /run/user and an empty temp dir in for the system's,
// with XDG_RUNTIME_DIR unset, and returns the two directories a daemon's socket could be in.
func clientEnv(t *testing.T) (tmpSock, runUserSock string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the /run/user fallback is Linux-only")
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	tmp, run := shortDir(t), shortDir(t)
	t.Setenv("TMPDIR", tmp)
	old := runUserDir
	runUserDir = run
	t.Cleanup(func() { runUserDir = old })
	uid := strconv.Itoa(os.Getuid())
	return filepath.Join(tmp, "lucy-"+uid, SocketFile), filepath.Join(run, uid, "lucy", SocketFile)
}

func mkSocketDir(t *testing.T, sock string, mode os.FileMode) {
	t.Helper()
	dir := filepath.Dir(sock)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
	serve(t, sock)
}

// With XDG_RUNTIME_DIR unset and a daemon serving /run/user/<uid>/lucy/lucy.sock, the client
// finds it; the temp-dir socket wins when a daemon serves there; with none it names both paths.
func TestClientSocketFindsTheRunUserDaemon(t *testing.T) {
	tmpSock, runSock := clientEnv(t)

	sock, tried, err := ClientSocket()
	if err != nil || sock != tmpSock || len(tried) != 2 || tried[0] != tmpSock || tried[1] != runSock {
		t.Fatalf("no daemon: %q %v %v, want the default %q and both paths tried", sock, tried, err, tmpSock)
	}

	mkSocketDir(t, runSock, 0o700)
	if sock, _, err = ClientSocket(); err != nil || sock != runSock {
		t.Fatalf("a daemon in /run/user: %q, %v, want %q", sock, err, runSock)
	}

	mkSocketDir(t, tmpSock, 0o700)
	if sock, _, err = ClientSocket(); err != nil || sock != tmpSock {
		t.Fatalf("daemons in both: %q, %v, want the temp-dir one %q", sock, err, tmpSock)
	}
}

// A directory at the fallback path that is not this user's alone is refused, as the daemon's own
// is, and a set XDG_RUNTIME_DIR leaves the lookup as it was.
func TestClientSocketRefusesAPlantedFallback(t *testing.T) {
	tmpSock, runSock := clientEnv(t)
	mkSocketDir(t, runSock, 0o755)
	if sock, _, err := ClientSocket(); err != nil || sock != tmpSock {
		t.Fatalf("a group- and world-readable directory: %q, %v, want it refused (default %q)", sock, err, tmpSock)
	}
	if err := os.Chmod(filepath.Dir(runSock), 0o700); err != nil {
		t.Fatal(err)
	}
	if sock, _, _ := ClientSocket(); sock != runSock {
		t.Fatalf("the same directory at 0700: %q, want %q", sock, runSock)
	}

	// A symlinked directory is refused too.
	link := filepath.Join(shortDir(t), "x")
	if err := os.Rename(filepath.Dir(runSock), link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(link, filepath.Dir(runSock)); err != nil {
		t.Fatal(err)
	}
	if sock, _, _ := ClientSocket(); sock != tmpSock {
		t.Fatalf("a symlinked directory: %q, want it refused (default %q)", sock, tmpSock)
	}

	own := shortDir(t)
	t.Setenv("XDG_RUNTIME_DIR", own)
	sock, tried, err := ClientSocket()
	if err != nil || sock != filepath.Join(own, "lucy", SocketFile) || len(tried) != 1 {
		t.Fatalf("XDG_RUNTIME_DIR set: %q %v %v, want only its own socket", sock, tried, err)
	}
}
