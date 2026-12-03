package takeover

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Stage is where the takeover gate is asked (D17).
type Stage string

// The stages. A held class passes every one; a suspended class passes only the work of a flight
// already in flight (checkout, push, proof and the forge); a class handed back, or never taken,
// passes none.
const (
	StageDispatch Stage = "dispatch" // a new dispatch of a Flight, or an adoption
	StageCheckout Stage = "checkout" // a run's checkout of the Runway's repository
	StagePush     Stage = "push"     // a run's push of its commit
	StageProof    Stage = "proof"    // a validation run's proof of a pull request's head
	StageMerge    Stage = "merge"    // a flight's merge
	// StageForge is the forge's reads and writes of a Runway's pull requests, for a flight in
	// flight: it passes when any class on record for the Runway, at its remote, is held or
	// suspended. Each merge is still decided per class (StageMerge, the merge.takeover rule).
	StageForge Stage = "forge"
)

// Ask is one question to the takeover gate about a Runway whose remote is a real repository.
type Ask struct {
	Org, Runway string
	Class       string // the Flight's task class; empty for none
	Remote      string // the Runway's remote, as it resolves now
	Stage       Stage
	// Shape is the Flight's shape (ship or research; hold for an adoption), checked when set.
	Shape string
	// Posture is the Flight's posture, checked when set: it may be stricter than the record's
	// ceiling, never looser.
	Posture policy.Posture
}

// Refuses says why the takeover gate refuses ask, given org's record of its class (found false
// when there is none); "" when it lets it through. It reads nothing. A real remote passes only for
// a class on record for the Runway whose remote now is the one recorded at take time, so a config
// change cannot carry a class to another repository.
func Refuses(ask Ask, rec Record, found bool) string {
	if ask.Class == "" {
		return "the Flight has no class: lucy flies a Flight on a real repository only in a class it holds; set spec.class"
	}
	if !found {
		return fmt.Sprintf("lucy does not hold class %s of org %s: no takeover of it is on record", ask.Class, ask.Org)
	}
	switch rec.State {
	case Held:
	case Suspended:
		if ask.Stage == StageDispatch || ask.Stage == StageMerge {
			return fmt.Sprintf("class %s is suspended (%s): no new dispatch and no merge until it is taken over again", ask.Class, rec.Why)
		}
	case HandedBack:
		return fmt.Sprintf("class %s was handed back: lucy holds it no longer", ask.Class)
	default:
		return fmt.Sprintf("class %s is in an unknown state %q", ask.Class, rec.State)
	}
	i := slices.IndexFunc(rec.Runways, func(rw Runway) bool { return rw.Name == ask.Runway })
	if i < 0 {
		return fmt.Sprintf("the takeover of class %s does not cover Runway %s", ask.Class, ask.Runway)
	}
	if recorded := rec.Runways[i].Remote; recorded != ask.Remote {
		return fmt.Sprintf("Runway %s's remote is now %s, not %s as recorded when class %s was taken: a config change does not carry a class to another repository; take it over again",
			ask.Runway, ask.Remote, recorded, ask.Class)
	}
	if ask.Shape != "" && ask.Shape != rec.Shape {
		return fmt.Sprintf("a %s Flight is not flown under the %s takeover of class %s", ask.Shape, rec.Shape, ask.Class)
	}
	if ask.Posture != "" && tower.Stricter(policy.Posture(rec.Posture), ask.Posture) {
		return fmt.Sprintf("the Flight's posture %s is looser than the takeover's %s: it may be stricter, never looser", ask.Posture, rec.Posture)
	}
	return ""
}

// forgeRefusal says why no record lets the forge reach Runway runway at remote; "" when one held
// or suspended covers it at that remote.
func forgeRefusal(ask Ask, recs []Record) string {
	for _, rec := range recs {
		if rec.State != Held && rec.State != Suspended {
			continue
		}
		if slices.ContainsFunc(rec.Runways, func(rw Runway) bool { return rw.Name == ask.Runway && rw.Remote == ask.Remote }) {
			return ""
		}
	}
	return fmt.Sprintf("lucy holds no class of org %s on Runway %s at the remote %s", ask.Org, ask.Runway, ask.Remote)
}

// Gate is the takeover gate (D17): one function, Check, asked at a Flight's dispatch, a run's
// checkout, push and proof, a merge and every forge call, by org, Runway and class.
type Gate struct {
	Store *eventstore.Store
	// Fixture reports whether remote is a local fixture, which passes as it always has. Nil
	// treats every remote as real.
	Fixture func(remote string) bool
	// Actor records a suspension (takeover.suspended): the daemon.
	Actor string
	// Recheck checks a held class's evidence again at dispatch and says why it regressed, "" when
	// it holds; Evidence when nil. Tests replace it.
	Recheck func(ctx context.Context, org, class string) (string, Evidence, error)
}

// Check asks the gate about ask and says why it refuses, "" when it lets it through. At a new
// dispatch of a held class it also checks the class's evidence again (the shadow report and the
// bench gate): when either has regressed it records takeover.suspended, with the failing evidence,
// and refuses. It never hands a class back.
func (g *Gate) Check(ctx context.Context, ask Ask) (string, error) {
	if g.Fixture != nil && g.Fixture(ask.Remote) {
		return "", nil
	}
	if ask.Stage == StageForge {
		recs, err := List(ctx, g.Store, ask.Org)
		if err != nil {
			return "", err
		}
		return forgeRefusal(ask, recs), nil
	}
	if ask.Class == "" {
		return Refuses(ask, Record{}, false), nil
	}
	rec, found, err := Get(ctx, g.Store, ask.Org, ask.Class)
	if err != nil {
		return "", err
	}
	if why := Refuses(ask, rec, found); why != "" || ask.Stage != StageDispatch {
		return why, nil
	}
	recheck := g.Recheck
	if recheck == nil {
		recheck = func(ctx context.Context, org, class string) (string, Evidence, error) {
			return Regressed(ctx, g.Store, org, class)
		}
	}
	why, ev, err := recheck(ctx, ask.Org, ask.Class)
	if err != nil || why == "" {
		return "", err
	}
	if err := Suspend(ctx, g.Store, g.Actor, rec, why, ev); err != nil {
		return "", err
	}
	return fmt.Sprintf("class %s is suspended (%s): no new dispatch and no merge until it is taken over again", ask.Class, why), nil
}

// Regressed checks org's class's evidence as a takeover would, the shadow report and the bench
// gate, and says why it no longer holds, "" when it does, with the evidence as it stands.
func Regressed(ctx context.Context, store *eventstore.Store, org, class string) (string, Evidence, error) {
	var why []string
	sh, blocked, err := shadowEvidence(ctx, store, org, class)
	switch {
	case errors.Is(err, errNoShadow):
		why = append(why, "the shadow class has no task")
	case err != nil:
		return "", Evidence{}, err
	case blocked:
		why = append(why, fmt.Sprintf("the shadow class is blocked: %d looser, %d not replayed, %d whose replay failed", sh.Looser, sh.NotReplayed, sh.Failed))
	}
	be, shut, err := benchEvidence(ctx, store, org, class)
	switch {
	case errors.Is(err, bench.ErrNoCases):
		why = append(why, "the bench gate has no cases")
	case err != nil:
		return "", Evidence{}, err
	case !be.Open:
		why = append(why, "the bench gate is shut: "+shut)
	}
	return strings.Join(why, "; "), Evidence{Shadow: sh, Bench: be}, nil
}

// Suspend records, as actor, that rec's class is suspended for why, with the evidence that failed
// (takeover.suspended): no new dispatch and no merge, while in-flight work continues, and the
// owner is asked. It records nothing when the record is no longer the one held as rec.
func Suspend(ctx context.Context, store *eventstore.Store, actor string, rec Record, why string, ev Evidence) error {
	return store.Update(ctx, func(tx *eventstore.Tx) error {
		now, ok, err := Get(ctx, tx, rec.Org, rec.Class)
		if err != nil || !ok || now.State != Held || now.ChangedSeq != rec.ChangedSeq {
			return err
		}
		_, err = tx.Append(ctx, Stream(rec.Org, rec.Class), eventstore.AnyVersion, actor,
			SuspendedEvent{Why: capWhy(why), Evidence: &ev})
		return err
	})
}

// maxWhy bounds a suspension's why.
const maxWhy = 1024

func capWhy(s string) string {
	if len(s) <= maxWhy {
		return s
	}
	cut := maxWhy
	for cut > 0 && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return s[:cut]
}
