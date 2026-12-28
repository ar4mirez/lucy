package runner

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sandbox"
)

// egressTimeout bounds a synchronous narrowing or lift while the runner is tending leases.
// Berth can wait longer for its lock. An expired caller refuses the run and only tries to lift
// its own hold, because berth may already be applying it.
const egressTimeout = 30 * time.Second

// egressReadTimeout bounds the read of the egress state for the record of a run that is not
// narrowed.
const egressReadTimeout = 5 * time.Second

// egressHolder identifies a run without truncating long Flight names or the digest.
func egressHolder(org, run string) string {
	sum := sha256.Sum256([]byte(org + "\x00" + run))
	return "lucy-" + base64.RawURLEncoding.EncodeToString(sum[:])
}

// ErrEgressUnavailable refuses a run in a container the runner must narrow (RequireEgress) when its
// provider cannot narrow a container's network for a run.
var ErrEgressUnavailable = errors.New("runner: the org's Sandbox provider cannot narrow its container's network to the run's egress set")

// ErrNoEgressSet refuses a run in a container the runner must narrow (RequireEgress) when its
// Runway names no egress set (spec.egress) to narrow the container to.
var ErrNoEgressSet = errors.New("runner: the run's Runway names no egress set (spec.egress) to narrow its container to")

// ErrNoRunway is what a ContainerPlacement.Egress source wraps when it holds no admitted Runway for
// the run, as for a runner started with --berth-socket and without the daemon's --resources. Such a
// run is not narrowed, as one whose Runway names no spec.egress is not, unless RequireEgress
// refuses it.
var ErrNoRunway = errors.New("runner: no admitted Runway for the run")

// narrow narrows the network of the run's org container to the run's egress set, the Runway's
// spec.egress, for as long as the run holds the container (release lifts it). It returns what the
// run's record says of it, "" when the placement narrows nothing (no Egress source: local fixtures
// and tests). A Runway that names no spec.egress is not narrowed, so one written before the field
// keeps the package registries its checks download from; one that names an empty set reaches no
// host.
//
// When the provider cannot narrow, the run goes on without its own narrowing unless
// RequireEgress refuses it. A provider that can and fails refuses the run.
func (c *ContainerPlacement) narrow(ctx context.Context, l Lease) (string, error) {
	if c.Egress == nil {
		if c.RequireEgress {
			return "", fmt.Errorf("%w: the runner reads no Runway egress sets", ErrEgressUnavailable)
		}
		return "", nil
	}
	set, declared, err := c.Egress(l.Org, l.Project)
	if errors.Is(err, ErrNoRunway) {
		// No Runway to read a set from: not narrowed, as before spec.egress, and a run that has no
		// repository and so needed no Runway still starts.
		if c.RequireEgress {
			return "", fmt.Errorf("%w: %w", ErrNoEgressSet, err)
		}
		return c.unnarrowedNote(ctx, l.Org, "", fmt.Sprintf("the runner reads no Runway %s/%s to take its egress set from", l.Org, l.Project)), nil
	}
	if err == nil && declared {
		set, err = sandbox.CheckEgress(set)
	}
	if err != nil {
		return "", fmt.Errorf("runner: the egress set of Runway %s/%s: %w", l.Org, l.Project, err)
	}
	if !declared {
		// Not narrowed, not even to nothing: a Runway written before spec.egress needs the package
		// registries its checks download from, and lucy does not guess them.
		if c.RequireEgress {
			return "", fmt.Errorf("%w: Runway %s/%s", ErrNoEgressSet, l.Org, l.Project)
		}
		return c.unnarrowedNote(ctx, l.Org, "", fmt.Sprintf("Runway %s/%s names no spec.egress", l.Org, l.Project)), nil
	}
	unnarrowed := func(why string) (string, error) {
		if c.RequireEgress {
			return "", fmt.Errorf("%w: %s", ErrEgressUnavailable, why)
		}
		return c.unnarrowedNote(ctx, l.Org, fmt.Sprintf(", not the run's egress set (%s)", sandbox.EgressSummary(set)), why), nil
	}
	eg, ok := c.Provider.(sandbox.Egress)
	if !ok {
		return unnarrowed("its Sandbox provider does not narrow a container's network for a run")
	}
	holder := egressHolder(l.Org, l.Run)
	deadline := time.Now().Add(egressTimeout)
	if !l.Expires.IsZero() && l.Expires.Before(deadline) {
		deadline = l.Expires
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("runner: cannot request the run's egress narrowing: %w", err)
	}
	err = eg.NarrowEgress(ctx, l.Org, holder, set)
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr // even an answer received too late cannot start this run
	}
	switch {
	case errors.Is(err, sandbox.ErrUnsupported):
		return unnarrowed(err.Error())
	case err != nil:
		// The provider may have narrowed part of it: lift what this run may hold.
		c.lift(l.Org, holder)
		return "", fmt.Errorf("runner: org %s's container could not be narrowed to the run's egress set: %w", l.Org, err)
	}
	c.mu.Lock()
	if c.narrowed == nil {
		c.narrowed = map[string]string{}
	}
	c.narrowed[l.Org] = l.Run
	c.mu.Unlock()
	return fmt.Sprintf("lucy: org %s's container reaches only the run's egress set: %s", l.Org, sandbox.EgressReach(set)), nil
}

// unnarrowedNote is what the record of every run that is not narrowed says of its container's
// network: what berth reports of its firewall, instead of what (the set the run asked for, if any),
// why, and any narrowing another holder left there, which the run neither lifts nor is refused for.
func (c *ContainerPlacement) unnarrowedNote(ctx context.Context, org, instead, why string) string {
	note := func(network string) string {
		return fmt.Sprintf("lucy: org %s's container %s during this run%s: %s", org, network, instead, why)
	}
	const existing = "uses its existing firewall"
	reader, ok := c.Provider.(sandbox.EgressReader)
	if !ok {
		return note(existing)
	}
	ctx, cancel := context.WithTimeout(ctx, egressReadTimeout)
	defer cancel()
	status, err := reader.EgressStatus(ctx, org)
	if errors.Is(err, sandbox.ErrUnsupported) {
		return note(existing)
	}
	if err != nil {
		return note("has a firewall whose state could not be read") + "; reading it: " + policy.Redact(err.Error())
	}
	network := existing
	switch {
	case status.Unrestricted():
		network = "has its firewall off, so its outbound network is unrestricted"
	case status.State == "off":
		network = "has its firewall off"
	case status.State == "unknown", status.State == "down":
		network = fmt.Sprintf("has a firewall berth could not confirm (state %s)", status.State)
	case !status.Known():
		network = fmt.Sprintf("has an egress state lucy does not know (%q)", policy.Redact(status.State))
	}
	n := status.Narrowing
	if status.Supported != nil && !*status.Supported || n == nil || n.Holder == "" {
		return note(network)
	}
	state := "in force"
	if !n.Applied || !status.Known() {
		state = "held, its enforcement unconfirmed"
	}
	return fmt.Sprintf("%s. A narrowing this run did not ask for is %s, held by %s, so its package downloads may fail. "+
		"The owner can inspect it with `berth fw show %s` and clear it with `berth fw unnarrow %s`, which also clears the owner's own narrowing. It allows only: %s",
		note(network), state, n.Holder, org, org, sandbox.EgressReach(n.Entries))
}

// lift asks to end only holder's narrowing. If the result is uncertain, berth can still hold it.
func (c *ContainerPlacement) lift(org, holder string) {
	eg, ok := c.Provider.(sandbox.Egress)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), egressTimeout)
	defer cancel()
	if err := eg.LiftEgress(ctx, org, holder); err != nil {
		slog.Warn("runner could not lift the run's egress narrowing of its org's container", "org", org, "holder", holder, "err", err)
	}
}
