//go:build linux

package peerns

import (
	"net"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// Supported says MountNS works here.
const Supported = true

func mountNS(c *net.UnixConn) (string, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return "", err
	}
	var cred *unix.Ucred
	var serr error
	if err := raw.Control(func(fd uintptr) {
		cred, serr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return "", err
	}
	if serr != nil {
		return "", serr
	}
	if cred.Pid <= 0 {
		return "", ErrUnsupported
	}
	return os.Readlink("/proc/" + strconv.Itoa(int(cred.Pid)) + "/ns/mnt")
}

func selfNS() (string, error) { return os.Readlink("/proc/self/ns/mnt") }
