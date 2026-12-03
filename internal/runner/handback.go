package runner

import (
	"context"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// FlightRuns returns every run of the flight, including runs queued before the Tower
// could record their start.
func (b *Broker) FlightRuns(ctx context.Context, org, flight string) ([]RunInfo, error) {
	rows, err := b.store.QueryContext(ctx, `SELECT `+runColumns+` FROM runner_runs WHERE org = ? AND flight = ? ORDER BY generation`, org, flight)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only
	var runs []RunInfo
	for rows.Next() {
		ri, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, ri)
	}
	return runs, rows.Err()
}

// StopForHandback stops the run and withdraws its outstanding push clearance.
// A leased run keeps its fence solely to acknowledge the stop on heartbeat and finish.
func (b *Broker) StopForHandback(ctx context.Context, run string, seq int64) error {
	err := b.store.Update(ctx, func(tx *eventstore.Tx) error {
		ri, err := ReadRun(ctx, tx, run)
		if err != nil {
			return err
		}
		var events []eventstore.Payload
		if ri.PushDecisionSeq > 0 && !ri.Pushed && !ri.PushWithdrawn {
			events = append(events, PushWithdrawn{DecisionSeq: ri.PushDecisionSeq, HandbackSeq: seq})
		}
		switch {
		case ri.State == StateQueued:
			events = append(events, StopRequested{}, Finished{Outcome: OutcomeStopped, Reason: "the owner handed the task class back"})
		case ri.State == StateLeased && !ri.Stop:
			events = append(events, StopRequested{})
		}
		if len(events) == 0 {
			return nil
		}
		_, err = tx.Append(ctx, Stream(ri.Org, run), ri.Version, ActorDaemon, events...)
		return err
	})
	if err == nil {
		b.dropAnswer(run)
	}
	return err
}

func (b *Broker) checkDelivery(ctx context.Context, tx *eventstore.Tx, ri RunInfo) error {
	if ri.Stop {
		return ErrFenced
	}
	if b.Handback == nil {
		return nil
	}
	closed, err := b.Handback(ctx, tx, ri)
	if err == nil && closed {
		return ErrFenced
	}
	return err
}
