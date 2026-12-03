package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/ar4mirez/lucy/internal/autonomy"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// takeoverRunway reads a Runway for a takeover from the config the daemon runs on (D17): its
// repository, its remote as the worktree pool resolves it, the branch changes land on and the
// posture its AutonomyPolicy level sets. It reads only: it opens no gate.
func (h *hostedTower) takeoverRunway(worktrees *worktree.Source) func(org, name string) (takeover.RunwayConfig, bool) {
	return func(org, name string) (takeover.RunwayConfig, bool) {
		h.mu.Lock()
		admitted := h.set.Admitted()
		h.mu.Unlock()
		policies := map[string]spec.Resource{}
		var runway *spec.Resource
		for _, r := range admitted {
			switch {
			case r.APIVersion == spec.CoreAPIVersion && r.Kind == "AutonomyPolicy":
				policies[r.Metadata.Namespace+"/"+r.Metadata.Name] = r
			case r.APIVersion == spec.LucyAPIVersion && r.Kind == "Runway" && r.Metadata.Namespace == org && r.Metadata.Name == name:
				runway = &r
			}
		}
		if runway == nil {
			return takeover.RunwayConfig{}, false
		}
		var out takeover.RunwayConfig
		out.Repository, _ = runway.Spec["repository"].(string)
		out.Branch, _ = runway.Spec["defaultBranch"].(string)
		if out.Branch == "" {
			out.Branch = "main"
		}
		posture, sets, err := autonomy.RunwayPosture(*runway, policies)
		if sets {
			out.Posture = string(posture)
		}
		out.PostureErr = err
		if out.Repository != "" {
			remote, ok, err := worktrees.RemoteOf(org, name)
			if !ok && err == nil {
				out.Repository = "" // the pool places runs of this Runway in no repository
			}
			out.Remote, out.RemoteErr = remote, err
		}
		return out, true
	}
}

// requiredChecks reads, through the org's gateway, the checks the forge requires on rw's branch.
// It reads only, from the remote resolved at take time. An org with no forge route, or whose
// forge identity is not verified, reports none.
func (f *hostedForge) requiredChecks(ctx context.Context, org string, rw takeover.Runway) ([]string, error) {
	if _, ok := f.bindings[org]; !ok {
		return nil, errors.New("the org has no forge route, so its forge is a stub that reads nothing")
	}
	if !f.verified(org) && !f.probe(ctx, org) {
		return nil, errors.New("the org's forge identity has not been verified")
	}
	checks, err := f.client.RequiredChecks(ctx, org, rw.Remote, rw.Branch)
	if err != nil {
		return nil, err
	}
	return checks, nil
}

// takeoverGates is the daemon's takeover gate (D17): every path to a real remote asks it, at a
// Flight's dispatch, a run's checkout, push and proof, a merge and every forge call. A Runway that
// names no repository has no remote to reach; a local fixture passes, as it always has; a real
// remote passes only as the takeover record says (takeover.Gate).
type takeoverGates struct {
	gate      *takeover.Gate
	store     *eventstore.Store
	worktrees *worktree.Source
}

func newTakeoverGates(store *eventstore.Store, worktrees *worktree.Source) *takeoverGates {
	return &takeoverGates{store: store, worktrees: worktrees, gate: &takeover.Gate{Store: store, Actor: tower.ActorDaemon,
		Fixture: func(remote string) bool { return fixtureGate(remote) == nil }}}
}

// check asks the gate about a: its Remote is the Runway's, as it resolves now.
func (g *takeoverGates) check(ctx context.Context, a takeover.Ask) error {
	remote, ok, err := g.worktrees.RemoteOf(a.Org, a.Runway)
	switch {
	case errors.Is(err, ErrTakeoverGate):
		return err
	case err != nil:
		return fmt.Errorf("%w: %v", ErrTakeoverGate, err)
	case !ok:
		return nil // the Runway names no repository: its runs have no checkout and nothing to push
	}
	a.Remote = remote
	return g.ask(ctx, a)
}

// ask asks the gate about a, whose Remote is set.
func (g *takeoverGates) ask(ctx context.Context, a takeover.Ask) error {
	why, err := g.gate.Check(ctx, a)
	if err != nil {
		return fmt.Errorf("%w: the takeover record could not be read: %v", ErrTakeoverGate, err)
	}
	if why != "" {
		return fmt.Errorf("%w: %s", ErrTakeoverGate, why)
	}
	return nil
}

// run asks the gate about a stage of a run of org's flight on Runway project at remote: the class
// is the flight's, as its dispatch recorded it.
func (g *takeoverGates) run(ctx context.Context, org, project, flight, remote string, stage takeover.Stage) error {
	a := takeover.Ask{Org: org, Runway: project, Remote: remote, Stage: stage}
	if fixtureGate(remote) != nil {
		class, _, err := tower.FlightClass(ctx, g.store, org, flight)
		if err != nil {
			return fmt.Errorf("%w: the flight's class could not be read: %v", ErrTakeoverGate, err)
		}
		a.Class = class
	}
	return g.ask(ctx, a)
}

// checkout implements worktree.Source's Gate: a run's checkout.
func (g *takeoverGates) checkout(broker *runner.Broker) func(ctx context.Context, org, project, run, remote string) error {
	return func(ctx context.Context, org, project, run, remote string) error {
		flight := ""
		if fixtureGate(remote) != nil {
			ri, err := broker.Run(ctx, run)
			if err != nil {
				return fmt.Errorf("%w: the run could not be read: %v", ErrTakeoverGate, err)
			}
			flight = ri.Flight
		}
		return g.run(ctx, org, project, flight, remote, takeover.StageCheckout)
	}
}

// forge asks the gate about a forge call for org's Runway project at remote.
func (g *takeoverGates) forge(org, project, remote string) error {
	return g.ask(context.Background(), takeover.Ask{Org: org, Runway: project, Remote: remote, Stage: takeover.StageForge})
}

// MergeRefusal implements tower.Takeover: a merge, under posture.
func (g *takeoverGates) MergeRefusal(ctx context.Context, org, project, class string, posture policy.Posture) (string, error) {
	remote, ok, err := g.worktrees.RemoteOf(org, project)
	switch {
	case err != nil:
		return "the Runway's remote does not resolve: " + err.Error(), nil
	case !ok:
		return "the Runway names no repository", nil
	}
	return g.gate.Check(ctx, takeover.Ask{Org: org, Runway: project, Class: class, Remote: remote, Stage: takeover.StageMerge, Posture: posture})
}
