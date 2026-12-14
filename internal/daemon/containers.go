package daemon

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/server"
)

// The idle stop's cadence (LUCY-SBX-001): every IdleEvery the daemon asks each org whose Sandbox
// binding it holds whether its container has had no work for IdleAfter. A shorter IdleEvery only
// finds an idle container sooner; the idle time itself is counted from the org's last work.
const (
	DefaultIdleEvery = time.Minute
	DefaultIdleAfter = sandbox.DefaultIdleAfter
)

// containerSet is the daemon's guarded access to the org containers (LUCY-SBX-001, LUCY-SBX-003):
// one *sandbox.Sandbox per org whose Sandbox binding the daemon opened, in front of that binding's
// provider. Every up, restart and down of a container, the owner's and the idle stop's, goes
// through its Sandbox, so none reaches a provider without a recorded policy clearance. It
// implements server.Containers.
//
// An org's Sandbox is made once and kept: it serializes the org's operations, and a config reload
// must not make a second one that could run beside it. Its provider is looked up in the placement
// set at each call, so a reload that changes or drops the binding applies to the next call, and an
// org whose binding is gone is refused before anything is decided or recorded.
type containerSet struct {
	store    *eventstore.Store
	sessions sandbox.Sessions
	activity sandbox.Activity
	provs    *placementSet
	log      *slog.Logger
	now      func() time.Time

	mu  sync.Mutex
	sbs map[string]*sandbox.Sandbox
}

var _ server.Containers = (*containerSet)(nil)

// newContainerSet returns the containers of the orgs provs holds a provider for. broker is the
// live sessions' source and the orgs' activity.
func newContainerSet(store *eventstore.Store, broker *runner.Broker, provs *placementSet, log *slog.Logger) *containerSet {
	return &containerSet{store: store, sessions: broker, activity: broker, provs: provs, log: log, now: time.Now,
		sbs: map[string]*sandbox.Sandbox{}}
}

// sandbox returns org's Sandbox, made on first use, or sandbox.ErrNoBinding when the daemon holds
// no provider for it.
func (c *containerSet) sandbox(org string) (*sandbox.Sandbox, error) {
	if c.provs.provider(org) == nil {
		return nil, sandbox.ErrNoBinding
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if sb, ok := c.sbs[org]; ok {
		return sb, nil
	}
	sb, err := sandbox.New(c.store, bound{c.provs, org}, c.sessions)
	if err != nil {
		return nil, err
	}
	c.sbs[org] = sb
	return sb, nil
}

// Request implements server.Containers.
func (c *containerSet) Request(ctx context.Context, org string, op sandbox.Op, by sandbox.Requester) (sandbox.Result, error) {
	if !sandbox.ValidOrg(org) {
		return sandbox.Result{}, errors.New("sandbox: not an org name")
	}
	sb, err := c.sandbox(org)
	if err != nil {
		return sandbox.Result{}, err
	}
	return sb.Request(ctx, org, op, by)
}

// Held implements server.Containers. What waits on the owner is read from the log, so it is the
// same after a restart, and it is listed whether or not the org's binding is open now.
func (c *containerSet) Held(ctx context.Context) ([]sandbox.Held, error) {
	return sandbox.HeldOps(ctx, c.store)
}

// Confirm implements server.Containers. It touches no container, but only an org the daemon holds a
// Sandbox binding for can be confirmed: its next request is the one the confirmation clears.
func (c *containerSet) Confirm(ctx context.Context, org string, op sandbox.Op, decision int64) (policy.Approval, error) {
	if !sandbox.ValidOrg(org) {
		return policy.Approval{}, errors.New("sandbox: not an org name")
	}
	sb, err := c.sandbox(org)
	if err != nil {
		return policy.Approval{}, err
	}
	return sb.Confirm(ctx, org, op, decision)
}

// stopIdle runs one idle check over the orgs the daemon holds a binding for and logs what it did.
// One org's failure does not stop the others.
func (c *containerSet) stopIdle(ctx context.Context, after time.Duration) {
	for _, org := range c.provs.orgs() {
		sb, err := c.sandbox(org)
		if err != nil {
			continue // its binding went away since the list was made
		}
		r, err := sb.StopIdle(ctx, org, c.activity, c.now(), after)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			c.log.Warn("idle check of an org's container failed", "org", org, "err", err)
		case r.Stop == nil:
		case r.Stop.Acted:
			c.log.Info("an idle org's container was stopped", "org", org, "last_work", r.Last)
		default:
			c.log.Info("an idle org's container was not stopped: its stop waits on the owner", "org", org,
				"outcome", string(r.Stop.Outcome), "live_sessions", len(r.Stop.LiveSessions))
		}
	}
}

// runIdle checks for idle containers every `every` until ctx ends: the idle stop on a timer.
func (c *containerSet) runIdle(ctx context.Context, every, after time.Duration) {
	if every <= 0 {
		every = DefaultIdleEvery
	}
	if after <= 0 {
		after = DefaultIdleAfter
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.stopIdle(ctx, after)
		}
	}
}

// bound is the provider an org's Sandbox runs through: whatever the placement set holds for the org
// now. With none, every call answers sandbox.ErrNoBinding, and nothing reaches a container.
type bound struct {
	set *placementSet
	org string
}

var _ sandbox.Provider = bound{}

func (b bound) current() (sandbox.Provider, error) {
	if p := b.set.provider(b.org); p != nil {
		return p, nil
	}
	return nil, sandbox.ErrNoBinding
}

// Type implements sandbox.Provider.
func (b bound) Type() string {
	if p, err := b.current(); err == nil {
		return p.Type()
	}
	return ""
}

// Status implements sandbox.Provider.
func (b bound) Status(ctx context.Context, org string) (sandbox.Status, error) {
	p, err := b.current()
	if err != nil {
		return sandbox.Status{}, err
	}
	return p.Status(ctx, org)
}

// Do implements sandbox.Provider.
func (b bound) Do(ctx context.Context, org string, op sandbox.Op) error {
	p, err := b.current()
	if err != nil {
		return err
	}
	return p.Do(ctx, org, op)
}
