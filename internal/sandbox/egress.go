package sandbox

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// Egress is a Provider that narrows an org container's outbound network for the length of a run:
// while a narrowing is held, the container reaches only what the run's egress set covers, never
// more than the org's own allowlist, instead of the whole of that allowlist. Mounted Unix sockets,
// the run's gateway and git sockets among them, are not network and stay reachable.
//
// A Provider that lacks this interface, or answers ErrUnsupported, offers no run-specific
// enforcement. ErrNotFound means the org could not be found.
type Egress interface {
	// NarrowEgress narrows org's container to hosts for holder, the run's unique name for the hold. A container
	// holds one narrowing at a time, as it holds one live run: this replaces any narrowing held
	// before, whoever held it. An empty hosts allows no outbound network at all. A host the org's
	// allowlist does not hold is refused, not added: a run's egress set never widens the org's. It
	// returns once the container's firewall enforces it, and holds across a restart of the
	// container until lifted. The owner's own narrowing may impose further restrictions.
	NarrowEgress(ctx context.Context, org, holder string, hosts []string) error
	// LiftEgress ends the narrowing holder holds. An owner's or another holder's narrowing
	// stays in place, and is no error.
	LiftEgress(ctx context.Context, org, holder string) error
}

// EgressReader reads the provider's current egress state without making a change.
type EgressReader interface {
	EgressStatus(ctx context.Context, org string) (EgressStatus, error)
}

// EgressStatus describes what is in force and whether the running image supports held narrowings.
// Supported is nil when the container is down.
type EgressStatus struct {
	State     string           `json:"state"`
	Supported *bool            `json:"supported"`
	Narrowing *EgressNarrowing `json:"narrowing"`
}

// Known reports whether State is one lucy knows; what any other means for the network is unsaid.
func (s EgressStatus) Known() bool {
	switch s.State {
	case "narrowed", "allowlist", "off", "down", "unknown":
		return true
	}
	return false
}

// Unrestricted reports that the container's firewall is off and no narrowing is enforced: it
// reaches every host.
func (s EgressStatus) Unrestricted() bool {
	return s.State == "off" && (s.Narrowing == nil || !s.Narrowing.Applied)
}

// EgressNarrowing is the reported narrowing. An owner's narrowing has no holder.
type EgressNarrowing struct {
	Holder  string   `json:"holder"`
	Entries []string `json:"entries"`
	Applied bool     `json:"applied"`
}

// MaxEgressHosts bounds a run's egress set.
const MaxEgressHosts = 64

// egressHost is a host a run's egress set may name: a lowercase DNS name of at least two labels,
// which covers itself and every name under it (a leading "*." means the same), or a provider preset
// such as "@go".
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
			return nil, fmt.Errorf("sandbox: %q is not a domain (lowercase, covering every name under it; a leading *. means the same) or a preset (@name)", h)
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

// EgressReach is an egress set as what a container held to it can reach.
func EgressReach(hosts []string) string {
	if len(hosts) == 0 {
		return EgressSummary(hosts)
	}
	return EgressSummary(hosts) + " (each name includes every name under it)"
}
