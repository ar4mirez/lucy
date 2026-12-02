// Package peerns tells which mount namespace the process on the far end of a Unix socket is in
// (D16). The runner records the namespace of a run's shim once its placement in the org's
// container is proven, and serves the run's gateway and git sockets only to peers in that same
// namespace. So another process on the host that connects to such a socket, by accident or
// naively, is refused.
//
// It does not stop a process of the daemon's own uid that acts deliberately: one that enters the
// container's namespaces, as a rootless container's user namespace allows, or ptraces a process in
// the container. Such a process can already open the daemon's socket, so it is inside the trust
// boundary already. On Linux 6.5 and later the peer is held by its pidfd (SO_PEERPIDFD), so a pid
// reused after the connect is refused; on older kernels only SO_PEERCRED's pid is read, and a peer
// whose pid is reused by a process in the container before its namespace is read is admitted.
//
// Nor does it guard against the Pilot: the Pilot is contained by what is mounted into its
// container, and every process in the container shares the namespace.
package peerns

import (
	"errors"
	"fmt"
	"net"
)

// ErrUnsupported is MountNS's error where the kernel does not report a peer's process: anywhere but
// Linux.
var ErrUnsupported = errors.New("peerns: a socket peer's mount namespace can be read only on Linux")

// MountNS returns the mount namespace of the process on the far end of c, a Unix socket
// connection: the link /proc/<pid>/ns/mnt names it, as "mnt:[<inode>]", for the pid the kernel
// reports for the peer (SO_PEERCRED), held by the peer's pidfd where the kernel has SO_PEERPIDFD.
func MountNS(c net.Conn) (string, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return "", fmt.Errorf("peerns: %T is not a Unix socket connection", c)
	}
	return mountNS(uc)
}

// Self is this process's own mount namespace.
func Self() (string, error) { return selfNS() }

// Listener admits only connections whose peer is in mount namespace NS: every other connection,
// and one whose peer's namespace cannot be read, is closed at once and reported to OnRefuse.
type Listener struct {
	net.Listener
	NS       string
	OnRefuse func(err error)
}

// Accept implements net.Listener.
func (l *Listener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ns, err := MountNS(c)
		switch {
		case err != nil:
			err = fmt.Errorf("peerns: the peer's mount namespace could not be read: %w", err)
		case l.NS == "" || ns != l.NS:
			err = fmt.Errorf("peerns: a peer in mount namespace %s, not the run's", ns)
		default:
			return c, nil
		}
		_ = c.Close()
		if l.OnRefuse != nil {
			l.OnRefuse(err)
		}
	}
}
