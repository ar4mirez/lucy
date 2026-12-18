package sandbox

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// Egress is a Provider that narrows an org container's outbound network for the length of a run:
// while a narrowing is held, the container reaches only the hosts of the run's egress set, never
// more than the org's own allowlist, instead of the whole of that allowlist. Mounted Unix sockets,
// the run's gateway and git sockets among them, are not network and stay reachable.
//
// berth does not offer it yet: lucy's side is built against this interface, and the berth API it
// needs is in docs/tech/egress.md. A Provider that does not implement it, or answers ErrUnsupported
// or ErrNotFound, leaves the container on the org's whole allowlist, and the runner says so.
type Egress interface {
	// NarrowEgress narrows org's container to hosts for holder, the run's process name. A container
	// holds one narrowing at a time, as it holds one live run: this replaces any narrowing held
	// before, whoever held it. An empty hosts allows no outbound network at all. A host the org's
	// allowlist does not hold is refused, not added: a run's egress set never widens the org's. It
	// returns once the container's firewall enforces it, and holds across a restart of the
	// container until lifted.
	NarrowEgress(ctx context.Context, org, holder string, hosts []string) error
	// LiftEgress ends the narrowing holder holds, so the container is back on the org's
	// allowlist. A narrowing holder does not hold is left as it is, and is no error.
	LiftEgress(ctx context.Context, org, holder string) error
}

// MaxEgressHosts bounds a run's egress set.
const MaxEgressHosts = 64

// egressHost is a host a run's egress set may name: a lowercase DNS name of at least two labels,
// optionally under a leading "*." for its subdomains, or a provider preset such as "@go".
var egressHost = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$|^@[a-z][a-z0-9-]{0,31}$`)

// CheckEgress checks a run's egress set: at most MaxEgressHosts hosts, each a DNS name or a preset,
// no more than 253 bytes, none twice. It returns the set in its order.
func CheckEgress(hosts []string) ([]string, error) {
	if len(hosts) > MaxEgressHosts {
		return nil, fmt.Errorf("sandbox: an egress set of %d hosts, more than %d", len(hosts), MaxEgressHosts)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if len(h) > 253 || !egressHost.MatchString(h) {
			return nil, fmt.Errorf("sandbox: %q is not a host name (lowercase, optionally under *.) or a preset (@name)", h)
		}
		if seen[h] {
			return nil, fmt.Errorf("sandbox: the egress set names %q twice", h)
		}
		seen[h] = true
		out = append(out, h)
	}
	return out, nil
}

// EgressSummary is an egress set as a run's note shows it.
func EgressSummary(hosts []string) string {
	if len(hosts) == 0 {
		return "no host"
	}
	return strings.Join(hosts, ", ")
}
