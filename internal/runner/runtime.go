package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/ar4mirez/lucy/internal/tower"
)

// Runtime is the Tower's Runtime seam over the runner protocol: starting a Pilot queues a run for
// a runner to lease, and polling it reads what the run's runner streamed. The session id the
// Tower records is the run id.
type Runtime struct {
	Broker *Broker
}

var _ tower.Runtime = Runtime{}

// Start implements tower.Runtime: it queues the flight's Pilot generation as a run. Starting a
// generation that is already queued or running returns its run rather than a second one: the
// Tower asks again when the daemon stopped after queueing the run but before recording its start.
// A request that no retry would make acceptable (an invalid task, a run id held by another
// flight's run, a generation older than the flight's newest) is refused with tower.ErrStartRefused,
// so the flight is grounded; any other error (the store, an outage) the Tower retries.
func (r Runtime) Start(ctx context.Context, req tower.PilotRequest) (string, error) {
	run := RunID(req.Flight, req.Generation)
	continues := req.Continues
	if req.Generation < 2 || !validContinues(continues) {
		continues = "" // a value no run is told: the run is as any other
	}
	// Kept before the run is queued, so a runner that leases it at once is told it.
	r.Broker.Guide(run, req.Guidance)
	err := r.Broker.Submit(ctx, Task{Run: run, Org: req.Org, Project: req.Project, Flight: req.Flight,
		Generation: req.Generation, Goal: req.Goal, Base: req.Base, Delivery: req.Delivery, Head: req.Head, PullRequest: req.PR,
		Continues: continues, Refresh: req.Refresh, FullReview: req.FullReview})
	if errors.Is(err, ErrExists) {
		ri, rerr := r.Broker.Run(ctx, run)
		if rerr != nil {
			return "", rerr
		}
		if ri.Org == req.Org && ri.Flight == req.Flight && ri.Generation == req.Generation {
			return run, nil
		}
	}
	if err != nil {
		r.Broker.dropAnswer(run) // nothing was queued: nothing is told
	}
	if errors.Is(err, ErrInvalid) || errors.Is(err, ErrExists) || errors.Is(err, ErrStale) {
		return "", fmt.Errorf("%w: %w", tower.ErrStartRefused, err)
	}
	if err != nil {
		return "", err
	}
	return run, nil
}

// Poll implements tower.Runtime. A run whose lease has expired is recorded as expired first, so
// a runner that went silent is seen as a lost Pilot, never as a busy one.
func (r Runtime) Poll(ctx context.Context, session string) (tower.PilotReport, error) {
	if _, err := r.Broker.expire(ctx, session); err != nil {
		return tower.PilotReport{}, err
	}
	ri, err := r.Broker.Run(ctx, session)
	if err != nil {
		return tower.PilotReport{}, err
	}
	switch ri.State {
	case StateQueued:
		d, deferred, err := r.Broker.deferral(ctx, ri)
		if err != nil {
			return tower.PilotReport{}, err
		}
		if deferred {
			return tower.PilotReport{State: tower.PilotQueued, Waiting: "resource policy deferred dispatch: " + d.Reason}, nil
		}
		return tower.PilotReport{State: tower.PilotQueued}, nil // waiting for a runner: the Tower never grounds a flight for lack of one
	case StateLeased:
		if ri.Asking {
			return tower.PilotReport{State: tower.PilotAsking, Activity: ri.Activity, Question: ri.Question}, nil
		}
		return tower.PilotReport{State: tower.PilotRunning, Activity: ri.Activity}, nil
	case StateDone:
		if ri.Validation() {
			if ri.Proven == "" || ri.Proven != ri.Head {
				return tower.PilotReport{State: tower.PilotFailed, Reason: "the validation run finished without lucy's proof of its head"}, nil
			}
			return tower.PilotReport{State: tower.PilotDone, Commit: ri.Proven}, nil
		}
		if ri.Research() {
			if ri.Report == "" {
				return tower.PilotReport{State: tower.PilotFailed, Reason: "the research run finished without a report"}, nil
			}
			return tower.PilotReport{State: tower.PilotDone, Report: ri.Report}, nil
		}
		if ri.PR <= 0 && ri.Pushed {
			return tower.PilotReport{State: tower.PilotDone, Branch: ri.PushBranch, Commit: ri.PushCommit, PushDecisionSeq: ri.PushDecisionSeq}, nil
		}
		if ri.PR <= 0 {
			return tower.PilotReport{State: tower.PilotFailed, Reason: "the run finished without a pull request"}, nil
		}
		return tower.PilotReport{State: tower.PilotDone, PR: ri.PR}, nil
	case StateFailed:
		return tower.PilotReport{State: tower.PilotFailed, Reason: ri.Reason}, nil
	case StateHandoff:
		return tower.PilotReport{State: tower.PilotHandoff, Reason: ri.Reason}, nil
	case StateNeedsOwner:
		if ri.RoutingEscalation.Reason != "" {
			return tower.PilotReport{State: tower.PilotEscalated, Need: ri.RoutingEscalation.Reason}, nil
		}
		return tower.PilotReport{State: tower.PilotNeedsOwner, Need: ri.Reason, Runner: ri.Runner}, nil
	case StateStopped:
		return tower.PilotReport{State: tower.PilotFailed, Reason: cmp.Or(ri.Reason, "the run was stopped")}, nil
	case StateLost:
		return tower.PilotReport{State: tower.PilotLost}, nil
	}
	return tower.PilotReport{}, fmt.Errorf("runner: run %s in unknown state %q", session, ri.State)
}

// Answer implements tower.Runtime: the owner's answer, which only the Tower relays, goes to the
// run's runner on its next heartbeat (LUCY-RUN-013).
func (r Runtime) Answer(ctx context.Context, session, answer string) error {
	return r.Broker.Answer(ctx, session, answer)
}

// Stop implements tower.Runtime. A session with no run has nothing to stop: a flight the owner
// cancels is grounded all the same.
func (r Runtime) Stop(ctx context.Context, session string) error {
	if err := r.Broker.Stop(ctx, session); err != nil && !errors.Is(err, ErrNoRun) {
		return err
	}
	return nil
}
