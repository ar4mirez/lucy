//go:build linux

package peerns

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Supported says MountNS works here.
const Supported = true

func mountNS(c *net.UnixConn) (string, error) {
	ns, _, err := peerNS(c, false)
	return ns, err
}

// peerNS reads the mount namespace of c's peer. With the kernel's SO_PEERPIDFD (Linux 6.5+) it
// holds the peer's pidfd: the pid it names must be the one SO_PEERCRED recorded, and the process
// must still be alive once its namespace is read, so a pid reused since the connect is refused.
// Where the kernel has no SO_PEERPIDFD, or noPidfd is set, it reads SO_PEERCRED's pid alone.
// viaPidfd says which.
func peerNS(c *net.UnixConn, noPidfd bool) (ns string, viaPidfd bool, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return "", false, err
	}
	var cred *unix.Ucred
	var cerr, perr error
	pidfd := -1
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if !noPidfd {
			pidfd, perr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
		}
	}); err != nil {
		return "", false, err
	}
	if perr == nil && pidfd >= 0 {
		defer func() { _ = unix.Close(pidfd) }()
	}
	if cerr != nil {
		return "", false, cerr
	}
	if cred.Pid <= 0 {
		return "", false, ErrUnsupported
	}
	if noPidfd || errors.Is(perr, unix.ENOPROTOOPT) || errors.Is(perr, unix.EINVAL) {
		ns, err := os.Readlink("/proc/" + strconv.Itoa(int(cred.Pid)) + "/ns/mnt")
		return ns, false, err
	}
	if perr != nil {
		return "", false, perr
	}
	pid, err := pidfdPid(pidfd)
	if err != nil {
		return "", true, err
	}
	if pid != int(cred.Pid) {
		return "", true, fmt.Errorf("peerns: the peer's pidfd names pid %d, not %d", pid, cred.Pid)
	}
	ns, err = os.Readlink("/proc/" + strconv.Itoa(pid) + "/ns/mnt")
	if err != nil {
		return "", true, err
	}
	if err := alive(pidfd); err != nil {
		return "", true, err
	}
	return ns, true, nil
}

// pidfdPid is the pid a pidfd names, from its fdinfo's "Pid:" line.
func pidfdPid(pidfd int) (int, error) {
	b, err := os.ReadFile("/proc/self/fdinfo/" + strconv.Itoa(pidfd)) // #nosec G304 -- this process's own fdinfo, for an fd it holds
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "Pid:"); ok {
			return strconv.Atoi(strings.TrimSpace(v))
		}
	}
	return 0, errors.New("peerns: a pidfd's fdinfo has no Pid line")
}

// alive says the process a pidfd refers to has not exited: signal 0 reaches it. EPERM means it
// exists but may not be signalled.
func alive(pidfd int) error {
	err := unix.PidfdSendSignal(pidfd, 0, nil, 0)
	if err == nil || errors.Is(err, unix.EPERM) {
		return nil
	}
	return fmt.Errorf("peerns: the peer has exited: %w", err)
}

func selfNS() (string, error) { return os.Readlink("/proc/self/ns/mnt") }
