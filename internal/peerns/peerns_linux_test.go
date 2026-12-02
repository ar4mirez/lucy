//go:build linux

package peerns

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// dialed returns the server side of a connection this process made to itself.
func dialed(t *testing.T) *net.UnixConn {
	t.Helper()
	l, sock := listen(t)
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	a, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a.(*net.UnixConn)
}

// kernelAtLeast says the running kernel is at least major.minor.
func kernelAtLeast(t *testing.T, major, minor int) bool {
	t.Helper()
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(unix.ByteSliceToString(u.Release[:]), ".", 3)
	if len(parts) < 2 {
		t.Fatalf("kernel release %q", u.Release)
	}
	ma, _ := strconv.Atoi(parts[0])
	mi, _ := strconv.Atoi(strings.TrimLeftFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' }))
	return ma > major || ma == major && mi >= minor
}

// On a kernel with SO_PEERPIDFD the peer's namespace is read through its pidfd; forced to the
// SO_PEERCRED read, the same peer, this process, is still found in its own namespace.
func TestPeerNSPaths(t *testing.T) {
	self, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		t.Fatal(err)
	}
	if kernelAtLeast(t, 6, 5) {
		ns, viaPidfd, err := peerNS(dialed(t), false)
		if err != nil || ns != self || !viaPidfd {
			t.Errorf("peerNS: %q, pidfd %v, %v; want %q through the pidfd", ns, viaPidfd, err, self)
		}
	}
	ns, viaPidfd, err := peerNS(dialed(t), true)
	if err != nil || ns != self || viaPidfd {
		t.Errorf("peerNS without the pidfd: %q, pidfd %v, %v; want %q", ns, viaPidfd, err, self)
	}
}

// A pidfd whose process has exited is refused.
func TestAnExitedPeerIsNotAlive(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pidfd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	if err != nil {
		_ = cmd.Wait()
		t.Skipf("pidfd_open: %v", err)
	}
	defer func() { _ = unix.Close(pidfd) }()
	_ = cmd.Wait()
	if err := alive(pidfd); err == nil {
		t.Error("an exited child's pidfd was taken as alive")
	}
}
