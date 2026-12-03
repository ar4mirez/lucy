package sim

import (
	"context"
	"fmt"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

type forgeWrite struct {
	kind     policy.Kind
	repo     string
	resource string
	head     string
	decision int64
}

func (w forgeWrite) clearedBy(d policy.DecisionRecord) bool {
	return d.Outcome == policy.Cleared && d.Kind == w.kind &&
		d.Target.Org+"/"+d.Target.Project == w.repo && d.Target.Resource == w.resource &&
		(w.kind == policy.KindReopen || (w.head != "" && d.Facts.HeadSHA == w.head))
}

// authorize checks the committed policy decision before acting on a write. A decision can
// authorize more than one call, for example when the Tower retries an errored merge.
func (f *Forge) authorize(ctx context.Context, w forgeWrite) error {
	if w.decision <= 0 {
		return tower.ErrNoDecision
	}
	events, err := f.store.ReadStreamAfter(ctx, policy.Stream, w.decision-1, 1)
	if err != nil {
		return err
	}
	if len(events) == 0 || events[0].Seq != w.decision || events[0].Type != (policy.DecisionRecord{}).EventType() {
		return tower.ErrNoDecision
	}
	d, err := eventstore.DecodeAs[policy.DecisionRecord](f.store.Registry(), events[0])
	if err != nil {
		return err
	}
	if !w.clearedBy(d) {
		return tower.ErrNoDecision
	}
	f.writes = append(f.writes, w)
	return nil
}

// CheckForgeWrites checks that every Tower write cites a matching clearance and that no merge
// took place under lucy's account outside that path.
func (f *Forge) CheckForgeWrites(decisions map[int64]policy.DecisionRecord) []error {
	var errs []error
	for _, w := range f.writes {
		if !w.clearedBy(decisions[w.decision]) {
			errs = append(errs, fmt.Errorf("the forge's %s on %s %s at %s has no cleared decision at seq %d",
				w.kind, w.repo, w.resource, w.head, w.decision))
		}
	}
	for _, m := range f.merges {
		if m.DecisionSeq == 0 && m.By != "" && m.By == f.Identity(m.Repo) {
			errs = append(errs, fmt.Errorf("the forge merged %s#%d at %s as lucy with no cleared decision",
				m.Repo, m.PR, m.HeadSHA))
		}
	}
	return errs
}
