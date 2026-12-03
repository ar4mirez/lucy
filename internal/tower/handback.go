package tower

import (
	"context"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
)

// GroundForHandback ends an active flight after the broker has stopped its runs.
// Grounding an adopted flight releases it from the Tower's care.
func (t *Tower) GroundForHandback(ctx context.Context, id string, seq int64) error {
	f := t.flights[id]
	if f == nil {
		return nil
	}
	var events []eventstore.Payload
	if f.state.Final() {
		if !f.issuesPending() {
			return nil
		}
		events = append(events, FinalFlightHandedBack{HandbackSeq: seq})
	} else {
		if f.validating != "" {
			events = append(events, Validated{Session: f.validating, Head: f.validatingHead, Reason: "the owner handed the task class back"})
		}
		if f.state == StateHolding || f.decision.Outcome == policy.Holding || f.unmerged {
			events = append(events, MergeWithdrawn{DecisionSeq: f.decision.DecisionSeq, HandbackSeq: seq})
		}
		events = append(events, Grounded{Reason: GroundHandback, Detail: "the owner handed the task class back"})
	}
	written, err := t.cfg.Store.Append(ctx, f.stream, f.version, ActorDaemon, events...)
	if err != nil {
		return err
	}
	for i, e := range written {
		f.version = e.StreamVersion
		f.apply(e, events[i])
	}
	return nil
}
