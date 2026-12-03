package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/gitpush"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// handbackRun reads the ownership gate inside the same transaction as a slot
// reservation, a push or proof clearance, or the consumption of a push token.
func handbackRun(ctx context.Context, tx *eventstore.Tx, ri runner.RunInfo) (bool, error) {
	class, _, err := tower.FlightClass(ctx, tx, ri.Org, ri.Flight)
	if err != nil || class == "" {
		return false, err
	}
	rec, _, err := takeover.Get(ctx, tx, ri.Org, class)
	return rec.State == takeover.HandedBack, err
}

func (h *hostedTower) handback(ctx context.Context, org, class, actor string) (api.HandbackResult, error) {
	// Keep dispatch, config publication and Tower actions ordered with the gate closing.
	h.reloadMu.Lock()
	defer h.reloadMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	rec, err := takeover.BeginHandback(ctx, h.store, org, class, actor)
	if err != nil {
		return api.HandbackResult{}, err
	}
	if !rec.HandbackComplete {
		if err := h.completeHandback(ctx, rec); err != nil {
			return api.HandbackResult{}, err
		}
	}
	rows, err := takeover.HandbackFlights(ctx, h.store, rec)
	if err != nil {
		return api.HandbackResult{}, err
	}
	out := api.HandbackResult{Org: org, Class: class, Flights: make([]api.HandbackFlight, 0, len(rows))}
	for _, r := range rows {
		f := api.HandbackFlight{Flight: r.Flight, State: r.State, Branch: r.Branch, PushedHead: r.PushedHead,
			PullRequest: r.PullRequest, UnpushedSlots: make([]api.HandbackSlot, 0, len(r.UnpushedSlots))}
		for _, sl := range r.UnpushedSlots {
			f.UnpushedSlots = append(f.UnpushedSlots, api.HandbackSlot(sl))
		}
		out.Flights = append(out.Flights, f)
	}
	return out, nil
}

// recoverHandbacks runs before the Tower can dispatch or take another step.
func (h *hostedTower) recoverHandbacks(ctx context.Context) error {
	records, err := takeover.PendingHandbacks(ctx, h.store)
	if err != nil {
		return err
	}
	for _, rec := range records {
		if err := h.completeHandback(ctx, rec); err != nil {
			return fmt.Errorf("ground the handed-back class %s/%s: %w", rec.Org, rec.Class, err)
		}
	}
	return nil
}

func (h *hostedTower) completeHandback(ctx context.Context, rec takeover.Record) error {
	slots, err := h.worktrees.List(ctx, rec.Org)
	if err != nil {
		return err
	}
	byRun := map[string][]worktree.SlotInfo{}
	for _, sl := range slots {
		byRun[sl.Run] = append(byRun[sl.Run], sl)
	}
	rows := map[string]takeover.HandbackFlight{}
	for _, st := range h.tw.Flights() {
		if st.Org != rec.Org || st.Class != rec.Class {
			continue
		}
		row, err := h.groundHandbackFlight(ctx, rec, st, byRun)
		if err != nil {
			return err
		}
		rows[st.ID] = row
	}
	for i := range h.set.Results {
		res := &h.set.Results[i]
		r := res.Resource
		if r == nil || r.APIVersion != spec.LucyAPIVersion || r.Kind != "Flight" || r.Metadata.Namespace != rec.Org ||
			!ready(*res) || h.configuredFlightClass(r) != rec.Class {
			continue
		}
		h.markHandedBack(res)
		if _, ok := rows[r.Metadata.Name]; !ok {
			rows[r.Metadata.Name] = takeover.HandbackFlight{Flight: r.Metadata.Name, State: "ready", UnpushedSlots: []takeover.HandbackSlot{}}
		}
	}
	if _, err := spec.Record(ctx, h.store, tower.ActorDaemon, *h.set); err != nil {
		return err
	}
	flights := make([]takeover.HandbackFlight, 0, len(rows))
	for _, row := range rows {
		flights = append(flights, row)
	}
	slices.SortFunc(flights, func(a, b takeover.HandbackFlight) int { return cmp.Compare(a.Flight, b.Flight) })
	return takeover.CompleteHandback(ctx, h.store, rec, flights)
}

func (h *hostedTower) groundHandbackFlight(ctx context.Context, rec takeover.Record, st tower.Status,
	byRun map[string][]worktree.SlotInfo) (takeover.HandbackFlight, error) {
	runs, err := h.broker.FlightRuns(ctx, st.Org, st.ID)
	if err != nil {
		return takeover.HandbackFlight{}, err
	}
	for _, ri := range runs {
		if err := h.broker.StopForHandback(ctx, ri.Run, rec.ChangedSeq); err != nil {
			return takeover.HandbackFlight{}, err
		}
	}
	if err := h.tw.GroundForHandback(ctx, st.ID, rec.ChangedSeq); err != nil {
		return takeover.HandbackFlight{}, err
	}
	st, _ = h.tw.Flight(st.ID)
	row := takeover.HandbackFlight{Flight: st.ID, State: string(st.State), Branch: st.Branch, PushedHead: st.PushedHead,
		UnpushedSlots: []takeover.HandbackSlot{}}
	if st.PR != 0 {
		repo, _ := h.worktrees.RepositoryOf(st.Org, st.Project)
		for _, rw := range rec.Runways {
			if rw.Name == st.Project {
				repo = rw.Repository
				break
			}
		}
		if gitpush.Repository(repo) {
			row.PullRequest = fmt.Sprintf("https://github.com/%s/pull/%d", repo, st.PR)
		}
	}
	if st.Adopted != nil {
		row.Branch = cmp.Or(st.Observed.HeadRef, st.Adopted.Branch)
		row.PushedHead = cmp.Or(st.Observed.HeadSHA, st.Adopted.Head)
	}
	var fallbackBranch string
	for _, ri := range runs {
		var pushed string
		if ri.Pushed {
			pushed = ri.PushCommit
			row.Branch, row.PushedHead = ri.PushBranch, pushed
		}
		if !ri.Validation() {
			fallbackBranch = cmp.Or(ri.PushBranch, fallbackBranch)
		}
		for _, sl := range byRun[ri.Run] {
			if !ri.Validation() {
				fallbackBranch = cmp.Or(sl.Branch, fallbackBranch)
			}
			mayStillWrite := ri.Stop || ri.State == runner.StateLeased || ri.State == runner.StateLost
			settled, err := h.worktrees.Pool.SettleHandback(ctx, sl, mayStillWrite, pushed, rec.ChangedSeq)
			if err != nil {
				return takeover.HandbackFlight{}, err
			}
			if settled.State == worktree.StateQuarantined && settled.Run == ri.Run {
				row.UnpushedSlots = append(row.UnpushedSlots, takeover.HandbackSlot{Repo: sl.Repo, Slot: sl.Slot})
			}
		}
	}
	row.Branch = cmp.Or(row.Branch, fallbackBranch)
	return row, nil
}

// configuredFlightClass honors the logged class of a flight already dispatched under this resource.
func (h *hostedTower) configuredFlightClass(r *spec.Resource) string {
	project, _ := r.Spec["runway"].(string)
	if st, ok := h.tw.Flight(r.Metadata.Name); ok && st.Org == r.Metadata.Namespace && st.Project == project {
		return st.Class
	}
	class, _ := r.Spec["class"].(string)
	return class
}

func (h *hostedTower) markHandedBack(res *spec.Result) {
	cond := spec.Condition{Type: ConditionDispatched, Status: spec.False, Reason: ReasonTakeoverGate, Message: takeover.HandbackWhy}
	for i, c := range res.Conditions {
		if c.Type == cond.Type {
			res.Conditions[i] = cond
			return
		}
	}
	res.Conditions = append(res.Conditions, cond)
}
