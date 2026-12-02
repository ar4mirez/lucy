//go:build !linux

package peerns

import "net"

// Supported says MountNS does not work here.
const Supported = false

func mountNS(*net.UnixConn) (string, error) { return "", ErrUnsupported }

func selfNS() (string, error) { return "", ErrUnsupported }
