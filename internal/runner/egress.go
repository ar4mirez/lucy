package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/ar4mirez/lucy/internal/sandbox"
)

// egressTimeout bounds one narrowing or lifting of an org container's network.
const egressTimeout = 30 * time.Second

// ErrEgressUnavailable refuses a run in a container the runner must narrow (RequireEgress) when its
// provider cannot narrow a container's network for a run.
var ErrEgressUnavailable = errors.New("runner: the org's Sandbox provider cannot narrow its container's network to the run's egress set")

// narrow narrows the network of the run's org container to the run's egress set, the Runway's
// spec.egress, for as long as the run holds the container (release lifts it). It returns what the
// run's record says of it, "" when the placement narrows nothing (no Egress source: local fixtures
// and tests).
//
// A provider that cannot narrow (berth does not yet: sandbox.Egress) leaves the container on the
// org's whole allowlist: the run goes on and its record says so, unless RequireEgress, which
// refuses the run instead. A provider that can and fails refuses the run, so a run never starts on
// a network it was not meant to have.
func (c *ContainerPlacement) narrow(ctx context.Context, l Lease) (string, error) {
	if c.Egress == nil {
		if c.RequireEgress {
			return "", fmt.Errorf("%w: the runner reads no Runway egress sets", ErrEgressUnavailable)
		}
		return "", nil
	}
	set, err := c.Egress(l.Org, l.Project)
	if err == nil {
		set, err = sandbox.CheckEgress(set)
	}
	if err != nil {
		return "", fmt.Errorf("runner: the egress set of Runway %s/%s: %w", l.Org, l.Project, err)
	}
	unnarrowed := func(why string) (string, error) {
		if c.RequireEgress {
			return "", fmt.Errorf("%w: %s", ErrEgressUnavailable, why)
		}
		return fmt.Sprintf("lucy: org %s's container keeps its whole firewall allowlist during this run, not the run's egress set (%s): %s",
			l.Org, sandbox.EgressSummary(set), why), nil
	}
	eg, ok := c.Provider.(sandbox.Egress)
	if !ok {
		return unnarrowed("its Sandbox provider does not narrow a container's network for a run")
	}
	holder := ProcessName(l.Run)
	ctx, cancel := context.WithTimeout(ctx, egressTimeout)
	defer cancel()
	err = eg.NarrowEgress(ctx, l.Org, holder, set)
	switch {
	case errors.Is(err, sandbox.ErrUnsupported), errors.Is(err, sandbox.ErrNotFound):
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
	return fmt.Sprintf("lucy: org %s's container reaches only the run's egress set: %s", l.Org, sandbox.EgressSummary(set)), nil
}

// lift ends holder's narrowing of org's container. A failure leaves the container narrowed, never
// wider, until the org's next run narrows it again or the owner lifts it with the provider.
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
