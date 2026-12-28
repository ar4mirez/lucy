package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/decision"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Approvals lets the owner approve a flight's merge: the hosted Tower (TowerQuestions).
type Approvals interface {
	// Approve records the owner's approval of the merge the flight holds for, or fails with
	// ErrNotHolding when the flight holds for none.
	Approve(ctx context.Context, flight string) (tower.Status, error)
	// Refresh recovers the flight's open pull request with a new run (tower.Refresh), and says
	// which: tower.RefreshStarted or tower.ReproveStarted.
	Refresh(ctx context.Context, flight string, fullReview bool) (tower.Status, string, error)
	// AcknowledgeReopen records the owner's acknowledgement of the report of issue, which flight's
	// merge closed and lucy reopened (LUCY-VAL-009).
	AcknowledgeReopen(ctx context.Context, flight string, issue int) error
	// MergeNow has the Tower decide the flight's merge now, through its one merge function.
	MergeNow(ctx context.Context, flight string) (tower.Status, error)
	// Cancel stops the flight's live run and grounds it as cancelled, recorded under by. run, when
	// not 0, must be the flight's current run.
	// It reports whether a live run was told to stop.
	Cancel(ctx context.Context, org, flight string, run int, by string) (st tower.Status, stopped bool, err error)
}

// ErrNotHolding refuses an approval of a flight that holds for no merge.
var ErrNotHolding = errors.New("server: the flight holds for no approval")

// Refresh implements Approvals.
func (q TowerQuestions) Refresh(ctx context.Context, flight string, fullReview bool) (tower.Status, string, error) {
	q.Lock.Lock()
	defer q.Lock.Unlock()
	return q.Tower.RefreshWithReview(ctx, flight, fullReview)
}

// Approve implements Approvals: the owner's approval, recorded as the owner's.
func (q TowerQuestions) Approve(ctx context.Context, flight string) (tower.Status, error) {
	q.Lock.Lock()
	defer q.Lock.Unlock()
	if st, ok := q.Tower.Flight(flight); !ok || st.State != tower.StateHolding {
		return tower.Status{}, ErrNotHolding
	}
	if err := q.Tower.Approve(ctx, flight, policy.ByOwner); err != nil {
		return tower.Status{}, err
	}
	st, _ := q.Tower.Flight(flight)
	return st, nil
}

func (s *Server) catalog(ctx context.Context, p *api.CatalogParams) (api.CatalogList, error) {
	rows, err := decision.List(ctx, s.opts.Store, p.All)
	if err != nil {
		return api.CatalogList{}, err
	}
	out := api.CatalogList{Decisions: []api.CatalogDecision{}}
	for _, r := range rows {
		d := api.CatalogDecision{ID: r.ID(), Kind: r.Kind, Org: r.Org, Subject: r.Subject, Scope: r.Scope(), Lifecycle: r.Lifecycle,
			Summary: r.Summary, Body: r.Body, Ref: r.Ref, Waiting: r.Waiting, Opened: r.Opened, Updated: r.Updated, AnsweredBy: r.AnsweredBy,
			AnsweredAt: r.AnsweredAt, ProposalID: r.ProposalID, ProposedBy: r.ProposedBy, Proposed: r.Proposed, ProposalTruncated: r.ProposalTruncated}
		if r.SupersededBy > 0 {
			d.SupersededBy = decision.Row{Seq: r.SupersededBy}.ID()
		}
		for _, o := range r.Options() {
			d.Options = append(d.Options, api.CatalogOption{ID: o.ID, Description: o.Description})
		}
		out.Decisions = append(out.Decisions, d)
	}
	return out, nil
}

func (s *Server) approve(ctx context.Context, p *api.ApproveParams) (api.ApproveResult, error) {
	if s.opts.Approvals == nil {
		return api.ApproveResult{}, api.NewError(api.CodeUnavailable, "this daemon hosts no Tower")
	}
	st, err := s.opts.Approvals.Approve(ctx, p.Flight)
	if errors.Is(err, ErrNotHolding) {
		return api.ApproveResult{}, api.NewError(api.CodeInvalidParams, "flight "+p.Flight+" holds for no approval; lucy decisions lists what does")
	}
	if errors.Is(err, tower.ErrProofOnly) {
		return api.ApproveResult{}, api.NewError(api.CodeInvalidParams, strings.TrimPrefix(err.Error(), "tower: "))
	}
	if err != nil {
		return api.ApproveResult{}, err
	}
	return api.ApproveResult{Flight: st.ID, State: string(st.State)}, nil
}

func (s *Server) flights(_ context.Context, _ *api.NoParams) (api.FlightList, error) {
	out := api.FlightList{Flights: []api.FlightInfo{}}
	if s.opts.Flights != nil {
		out.Flights = append(out.Flights, s.opts.Flights()...)
	}
	return out, nil
}

func (s *Server) reload(ctx context.Context, _ *api.NoParams) (api.ReloadResult, error) {
	if s.opts.Reload == nil {
		return api.ReloadResult{}, api.NewError(api.CodeUnavailable, "this daemon reloads no config")
	}
	return s.opts.Reload(ctx)
}

// AcknowledgeReopen implements Approvals.
func (q TowerQuestions) AcknowledgeReopen(ctx context.Context, flight string, issue int) error {
	q.Lock.Lock()
	defer q.Lock.Unlock()
	return q.Tower.AcknowledgeReopen(ctx, flight, issue, tower.ActorOwner)
}

func (s *Server) decisionsAck(ctx context.Context, p *api.AckParams) (api.AckResult, error) {
	if s.opts.Approvals == nil {
		return api.AckResult{}, api.NewError(api.CodeUnavailable, "this daemon hosts no Tower")
	}
	var seq int64
	if _, err := fmt.Sscanf(strings.ToUpper(p.ID), "DEC-%d", &seq); err != nil || seq <= 0 {
		return api.AckResult{}, api.FieldError(api.CodeInvalidParams, "id", "name the decision as DEC-NNNN, as lucy decisions lists it")
	}
	d, ok, err := decision.Get(ctx, s.opts.Store, seq)
	if err != nil {
		return api.AckResult{}, err
	}
	if !ok || d.Kind != decision.KindReopened || d.Lifecycle != decision.Open {
		return api.AckResult{}, api.FieldError(api.CodeInvalidParams, "id", "no open report of a reopened issue has this id; lucy decisions lists them")
	}
	flight, issue, ok := decision.ParseReopened(d.Subject)
	if !ok {
		return api.AckResult{}, api.FieldError(api.CodeInvalidParams, "id", "the decision names no flight and issue")
	}
	if err := s.opts.Approvals.AcknowledgeReopen(ctx, flight, issue); err != nil {
		return api.AckResult{}, err
	}
	return api.AckResult{ID: d.ID(), Flight: flight, Issue: issue}, nil
}

// MergeNow implements Approvals.
func (q TowerQuestions) MergeNow(ctx context.Context, flight string) (tower.Status, error) {
	q.Lock.Lock()
	defer q.Lock.Unlock()
	return q.Tower.MergeNow(ctx, flight)
}

func (s *Server) flightsMerge(ctx context.Context, p *api.MergeParams) (api.MergeResult, error) {
	if s.opts.Approvals == nil {
		return api.MergeResult{}, api.NewError(api.CodeUnavailable, "this daemon hosts no Tower")
	}
	st, err := s.opts.Approvals.MergeNow(ctx, p.Flight)
	if errors.Is(err, tower.ErrNoFlight) {
		return api.MergeResult{}, api.NewError(api.CodeInvalidParams, "no flight "+p.Flight+"; lucy flights lists them")
	}
	if errors.Is(err, tower.ErrNotInReview) {
		return api.MergeResult{}, api.NewError(api.CodeInvalidParams, "flight "+p.Flight+" has no pull request in review or holding; lucy flights shows its state")
	}
	if err != nil {
		return api.MergeResult{}, err
	}
	return api.MergeResult{Flight: st.ID, State: string(st.State), Outcome: string(st.Outcome), Rule: st.Rule, Reason: st.Why}, nil
}

// flightsRefresh recovers, as the owner, a flight's open pull request (issue 284).
func (s *Server) flightsRefresh(ctx context.Context, p *api.RefreshParams) (api.RefreshResult, error) {
	if s.opts.Approvals == nil {
		return api.RefreshResult{}, api.NewError(api.CodeUnavailable, "this daemon hosts no Tower")
	}
	st, action, err := s.opts.Approvals.Refresh(ctx, p.Flight, p.FullReview)
	switch {
	case errors.Is(err, tower.ErrNoFlight):
		return api.RefreshResult{}, api.NewError(api.CodeInvalidParams, "no flight "+p.Flight+"; lucy flights lists them")
	case errors.Is(err, tower.ErrNoRefresh):
		return api.RefreshResult{}, api.NewError(api.CodeInvalidParams, strings.TrimPrefix(err.Error(), "tower: "))
	case err != nil:
		return api.RefreshResult{}, err
	}
	return api.RefreshResult{Flight: st.ID, State: string(st.State), Action: action}, nil
}

// Cancel implements Approvals.
func (q TowerQuestions) Cancel(ctx context.Context, org, flight string, run int, by string) (tower.Status, bool, error) {
	q.Lock.Lock()
	defer q.Lock.Unlock()
	return q.Tower.Cancel(ctx, flight, org, run, by)
}

// flightsCancel cancels, as the owner, a flight's live run and the flight (issue 230).
func (s *Server) flightsCancel(ctx context.Context, p *api.CancelParams) (api.CancelResult, error) {
	if s.opts.Approvals == nil {
		return api.CancelResult{}, api.NewError(api.CodeUnavailable, "this daemon hosts no Tower")
	}
	caller, _ := api.CallerFrom(ctx)
	by := caller.Actor()
	st, stopped, err := s.opts.Approvals.Cancel(ctx, p.Org, p.Flight, p.Run, by)
	switch {
	case errors.Is(err, tower.ErrNoFlight):
		return api.CancelResult{}, api.FieldError(api.CodeInvalidParams, "flight", "no flight "+p.Org+"/"+p.Flight+"; lucy flights lists them")
	case errors.Is(err, tower.ErrNoRun):
		return api.CancelResult{}, api.FieldError(api.CodeInvalidParams, "run", err.Error()+"; nothing was cancelled")
	case errors.Is(err, tower.ErrNotCancellable):
		return api.CancelResult{}, api.FieldError(api.CodeInvalidParams, "flight",
			"flight "+p.Org+"/"+p.Flight+" has no run to cancel ("+strings.TrimPrefix(err.Error(), tower.ErrNotCancellable.Error()+": ")+"); lucy flights shows its state")
	case err != nil:
		return api.CancelResult{}, err
	}
	out := api.CancelResult{Flight: st.ID, Org: st.Org, State: string(st.State), Reason: st.Reason, By: by, Stopped: stopped}
	if stopped {
		out.Run = st.Session
	}
	return out, nil
}

// flightsRespec re-specifies, as the owner, a flight in flight from its reloaded Flight resource,
// recorded under the caller's name (issue 290).
func (s *Server) flightsRespec(ctx context.Context, p *api.RespecParams) (api.RespecResult, error) {
	if s.opts.Respec == nil {
		return api.RespecResult{}, api.NewError(api.CodeUnavailable, "this daemon hosts no Tower")
	}
	caller, _ := api.CallerFrom(ctx)
	return s.opts.Respec(ctx, *p, caller.Actor())
}

// flightsAdopt adopts, as the owner, a pull request lucy did not open as a holder flight (D15).
func (s *Server) flightsAdopt(ctx context.Context, p *api.AdoptParams) (api.AdoptResult, error) {
	if s.opts.Adopt == nil {
		return api.AdoptResult{}, api.NewError(api.CodeUnavailable, "this daemon hosts no Tower")
	}
	if p.Class != "" && !spec.ValidClass(p.Class) {
		return api.AdoptResult{}, api.FieldError(api.CodeInvalidParams, "class", spec.ClassRule)
	}
	st, err := s.opts.Adopt(ctx, p.Org, p.Runway, p.PR, p.Class)
	if err != nil {
		return api.AdoptResult{}, err
	}
	out := api.AdoptResult{Flight: st.ID, State: string(st.State), PR: st.PR}
	if st.Adopted != nil {
		out.Author, out.Head = st.Adopted.Author, st.Adopted.Head
	}
	return out, nil
}

// flightsNew writes, as the owner, a new Flight resource and reloads the config, recorded under the
// caller's name (docs/tech/flight-new.md).
func (s *Server) flightsNew(ctx context.Context, p *api.FlightNewParams) (api.FlightNewResult, error) {
	if s.opts.NewFlight == nil {
		return api.FlightNewResult{}, api.NewError(api.CodeUnavailable, "this daemon writes no config")
	}
	caller, _ := api.CallerFrom(ctx)
	return s.opts.NewFlight(ctx, *p, caller.Actor())
}
