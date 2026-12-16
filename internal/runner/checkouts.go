package runner

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/sandbox"
)

// checkoutsTimeout bounds the registration of a run's managed checkout.
const checkoutsTimeout = 30 * time.Second

// register makes the run's Runway a managed checkout of its org's container: the directories
// whose names start with sandbox.CheckoutPrefix are checkouts of the Runway's repository, made with the
// container's lucy as their relay over the sockets in MountDir. It writes only when the entry is
// missing or differs, as after an upgrade moved the container's lucy. It registers no repository:
// the provider refuses one the org has not registered itself, and says how the owner does.
//
// Nothing is registered for a provider that has no managed checkouts, a placement given no
// Repository, or a Runway that names none.
func (c *ContainerPlacement) register(ctx context.Context, l Lease) error {
	reg, ok := c.Provider.(sandbox.Checkouts)
	if !ok || c.Repository == nil {
		return nil
	}
	repo, err := c.Repository(l.Org, l.Project)
	if err != nil {
		return fmt.Errorf("runner: the repository of Runway %s/%s: %w", l.Org, l.Project, err)
	}
	if repo == "" {
		return nil
	}
	fail := func(err error) error {
		return fmt.Errorf("runner: org %s's container would quarantine the checkouts of Runway %s, which its berth did not register: %w", l.Org, l.Project, err)
	}
	if l.Relay == "" {
		return fail(errors.New("the lucy in the container did not say where it is: install the runner's lucy version there"))
	}
	want := sandbox.Checkout{Prefix: sandbox.CheckoutPrefix(l.Org, l.Project), Repo: sandbox.GitHubRepo(repo), Relay: l.Relay, SocketDir: path.Clean(c.MountDir)}
	ctx, cancel := context.WithTimeout(ctx, checkoutsTimeout)
	defer cancel()
	have, err := reg.Checkouts(ctx, l.Org)
	if errors.Is(err, sandbox.ErrNotFound) {
		return fail(fmt.Errorf("managed checkouts need berth 0.17.0 or newer: %w", err))
	}
	if err != nil {
		return fail(err)
	}
	if slices.ContainsFunc(have, func(h sandbox.Checkout) bool {
		return h.Active && h.Prefix == want.Prefix && strings.EqualFold(h.Repo, want.Repo) && h.Relay == want.Relay && h.SocketDir == want.SocketDir
	}) {
		return nil
	}
	if err := reg.SetCheckout(ctx, l.Org, want); err != nil {
		return fail(err)
	}
	return nil
}
