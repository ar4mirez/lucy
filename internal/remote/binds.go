// Package remote is lucy's remote transport (LUCY-VIEW-006, LUCY-SEC-006): the same API over HTTPS
// on loopback and tailnet addresses only, with a self-signed certificate whose fingerprint devices
// pin, and paired devices' credentials, stored hashed, scoped, revocable and recorded, checked on
// every call. It is off until the owner names its addresses in config.toml.
package remote

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// MaxBinds bounds how many addresses the remote transport listens on.
const MaxBinds = 8

// tailnets are the address ranges a tailnet (Tailscale) assigns: its CGNAT IPv4 range and its
// IPv6 unique-local prefix. A bind address must be in one of them, or be loopback.
var tailnets = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// ErrBind refuses a bind address that is not loopback or a tailnet address, or is not one
// explicit address and port.
var ErrBind = errors.New("remote: bind only loopback or a named tailnet address, as ip:port")

// Binds checks each address the owner named and returns them: each an explicit IP literal and a
// port from 1 to 65535, loopback (127.0.0.0/8, ::1) or a tailnet address (100.64.0.0/10,
// fd7a:115c:a1e0::/48). A hostname, an unspecified address (0.0.0.0, ::), any other address, port
// 0, a zone, or the same address twice is refused, naming it.
func Binds(addrs []string) ([]netip.AddrPort, error) {
	if len(addrs) > MaxBinds {
		return nil, fmt.Errorf("%w: at most %d addresses", ErrBind, MaxBinds)
	}
	var out []netip.AddrPort
	for _, a := range addrs {
		a = strings.TrimSpace(a)
		ap, err := netip.ParseAddrPort(a)
		if err != nil {
			return nil, fmt.Errorf("%w: %q is not an ip:port (a hostname is not accepted)", ErrBind, a)
		}
		ip := ap.Addr()
		switch {
		case ip.Zone() != "":
			return nil, fmt.Errorf("%w: %q names a zone", ErrBind, a)
		case ip.IsUnspecified():
			return nil, fmt.Errorf("%w: %q listens on every address", ErrBind, a)
		case ap.Port() == 0:
			return nil, fmt.Errorf("%w: %q has no port", ErrBind, a)
		case !Allowed(ip):
			return nil, fmt.Errorf("%w: %q is neither loopback nor a tailnet address", ErrBind, a)
		}
		for _, o := range out {
			if o == ap {
				return nil, fmt.Errorf("%w: %q is named twice", ErrBind, a)
			}
		}
		out = append(out, ap)
	}
	return out, nil
}

// Allowed reports whether ip may be bound: loopback, or in a tailnet's range.
func Allowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return true
	}
	for _, p := range tailnets {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
