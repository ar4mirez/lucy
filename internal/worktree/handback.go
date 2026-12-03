package worktree

import (
	"context"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

func (p *Pool) checkHandback(ctx context.Context, tx *eventstore.Tx, run string, reserving bool) error {
	if p.Handback == nil {
		return nil
	}
	closed, err := p.Handback(ctx, tx, run, reserving)
	if err == nil && closed {
		return ErrNotHeld
	}
	return err
}

// SettleHandback keeps any slot with unlanded or uncertain work, with no fetch or
// changes to the checkout. A stopped run may still be writing until its runner sees
// the stop, and a live Pilot's container can hold work absent from the host checkout.
func (p *Pool) SettleHandback(ctx context.Context, slot SlotInfo, mayStillWrite bool, pushed string, seq int64) (SlotInfo, error) {
	repo := Repo{Org: slot.Org, Name: slot.Repo}
	defer p.lock(repo)()
	s, err := scanSlot(p.Store.QueryRowContext(ctx, `SELECT `+slotColumns+` FROM worktree_slots WHERE org = ? AND repo = ? AND slot = ?`,
		repo.Org, repo.Name, slot.Slot))
	if err != nil || s.Run != slot.Run || s.Handback || s.State == StateFree || s.State == StateDiscarded {
		return s, err
	}
	if s.State == StateLeased && s.BaseSHA == "" {
		err := p.settle(ctx, repo, s, Released{Slot: s.Slot, Run: s.Run, Proof: ProofUnprepared}, true)
		s.State = StateFree
		return s, err
	}
	v := verdict{head: s.Head, reason: s.Reason}
	if s.State == StateLeased {
		v, err = p.localVerdict(ctx, s, "matching")
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
		if err != nil {
			v = verdict{head: s.Head, reason: QuarantinedUnchecked}
		}
		if v.reason == "" && !mayStillWrite {
			switch v.head {
			case s.BaseSHA:
				v.proof = ProofEmpty
			case s.Validate:
				v.proof = ProofValidated
			case pushed:
				v.proof = ProofPushed
			}
		}
	}
	if v.proof != "" {
		err := p.settle(ctx, repo, s, Released{Slot: s.Slot, Run: s.Run, Head: v.head, Proof: v.proof}, true)
		s.State = StateFree
		return s, err
	}
	if v.reason == "" {
		v.reason = QuarantinedUnchecked
	}
	err = p.settle(ctx, repo, s, HandbackQuarantined{Quarantined: Quarantined{
		Slot: s.Slot, Run: s.Run, Head: v.head, Reason: v.reason}, HandbackSeq: seq}, true)
	s.Handback, s.State, s.Head, s.Reason = true, StateQuarantined, v.head, v.reason
	return s, err
}

func (p *Pool) localVerdict(ctx context.Context, s SlotInfo, ignored string) (verdict, error) {
	g := p.git()
	head, err := g.run(ctx, s.Path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return verdict{}, err
	}
	dirty, err := g.run(ctx, s.Path, "status", "--porcelain", "--untracked-files=all", "--ignored="+ignored)
	if err != nil {
		return verdict{}, err
	}
	v := verdict{head: head}
	if dirty != "" {
		v.reason = QuarantinedUncommitted
	}
	return v, nil
}
