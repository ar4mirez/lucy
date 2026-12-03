package takeover

import (
	"context"
	"errors"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// ErrNeverHeld is returned when there is no record of the class having been taken.
var ErrNeverHeld = errors.New("lucy has never held this class for this org")

// HandbackWhy is the reason a Ready Flight of a handed-back class is withheld.
const HandbackWhy = "the owner handed back this Flight's task class"

// HandbackFlight records one row of the hand-off table. Its cutoff is the handback
// being completed on this stream.
type HandbackFlight struct {
	Flight        string         `json:"flight"`
	State         string         `json:"state"`
	Branch        string         `json:"branch"`
	PushedHead    string         `json:"pushed_head"`
	PullRequest   string         `json:"pull_request"`
	UnpushedSlots []HandbackSlot `json:"unpushed_slots"`
}

// HandbackSlot identifies work kept for the owner, without exposing a host path.
type HandbackSlot struct {
	Repo string `json:"repo"`
	Slot int    `json:"slot"`
}

// HandbackCompleted ends grounding and commits the table.
type HandbackCompleted struct{}

func (HandbackFlight) EventType() string    { return "takeover.handback_flight" }
func (HandbackFlight) EventVersion() int    { return 1 }
func (HandbackCompleted) EventType() string { return "takeover.handback_completed" }
func (HandbackCompleted) EventVersion() int { return 1 }

// BeginHandback closes the gate in its own transaction, before any grounding.
func BeginHandback(ctx context.Context, store *eventstore.Store, org, class, actor string) (Record, error) {
	var rec Record
	err := store.Update(ctx, func(tx *eventstore.Tx) error {
		r, ok, err := Get(ctx, tx, org, class)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNeverHeld
		}
		rec = r
		if rec.State == HandedBack {
			return nil
		}
		evs, err := tx.Append(ctx, Stream(org, class), eventstore.AnyVersion, actor, HandedBackEvent{})
		if err != nil {
			return err
		}
		rec.State, rec.ChangedSeq = HandedBack, evs[0].Seq
		rec.Why, rec.ChangedAt, rec.ChangedBy = "", evs[0].Time, actor
		return nil
	})
	return rec, err
}

// CompleteHandback saves the table and its completion marker atomically.
func CompleteHandback(ctx context.Context, store *eventstore.Store, rec Record, flights []HandbackFlight) error {
	return store.Update(ctx, func(tx *eventstore.Tx) error {
		current, ok, err := Get(ctx, tx, rec.Org, rec.Class)
		if err != nil {
			return err
		}
		if !ok || current.State != HandedBack || current.ChangedSeq != rec.ChangedSeq || current.HandbackComplete {
			return ErrChanged
		}
		stream := Stream(rec.Org, rec.Class)
		for _, row := range flights {
			if _, err := tx.Append(ctx, stream, eventstore.AnyVersion, "daemon", row); err != nil {
				return err
			}
		}
		_, err = tx.Append(ctx, stream, eventstore.AnyVersion, "daemon", HandbackCompleted{})
		return err
	})
}

// HandbackFlights reads the completed table, which stays fixed as work is picked up.
func HandbackFlights(ctx context.Context, store *eventstore.Store, rec Record) ([]HandbackFlight, error) {
	flights := []HandbackFlight{}
	for after := rec.ChangedSeq; ; {
		batch, err := store.ReadStreamAfter(ctx, Stream(rec.Org, rec.Class), after, eventstore.MaxReadLimit)
		if err != nil {
			return nil, err
		}
		for _, e := range batch {
			switch e.Type {
			case (HandbackCompleted{}).EventType():
				return flights, nil
			case (HandbackFlight{}).EventType():
				row, err := eventstore.DecodeAs[HandbackFlight](store.Registry(), e)
				if err != nil {
					return nil, err
				}
				flights = append(flights, row)
			}
			after = e.Seq
		}
		if len(batch) < eventstore.MaxReadLimit {
			return nil, errors.New("takeover: the handback table is incomplete")
		}
	}
}
