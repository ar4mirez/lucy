package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/capability"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/worktree"
)

// The runner protocol's methods (LUCY-RUN-001): a thin mapping of the API onto the Broker, which
// records every lease, heartbeat, streamed event and finish in the event store.

func (s *Server) broker() (*runner.Broker, error) {
	if s.opts.Runs == nil {
		return nil, api.NewError(api.CodeUnavailable, "this daemon serves no runners")
	}
	return s.opts.Runs, nil
}

// runnerError maps the broker's refusals onto the API's errors.
func runnerError(err error) error {
	switch {
	case errors.Is(err, runner.ErrFenced):
		return api.NewError(api.CodeFenced, "stop the run's work and do not send under this fence again; lease a new run")
	case errors.Is(err, runner.ErrNoRun):
		return api.FieldError(api.CodeInvalidParams, "run", "no such run")
	case errors.Is(err, runner.ErrSequence):
		return api.FieldError(api.CodeInvalidParams, "events", "number a run's events from 1 without gaps; resend from the accepted number")
	case errors.Is(err, runner.ErrRunnerOrg):
		return api.FieldError(api.CodeRunnerOrg, "org", "a runner names the one org whose runs it leases")
	case errors.Is(err, runner.ErrPlacementProof):
		return api.FieldError(api.CodePlacementProof, "token", "the process's placement in its org's container is not proven: stop it and fail the run")
	case errors.Is(err, runner.ErrHostOrg):
		return api.FieldError(api.CodeHostOrg, "org", "host placement serves one org at a time; the owner changes it with `lucy runner host-org <org>` once no host run is live")
	case errors.Is(err, runner.ErrSandboxBusy):
		return api.NewError(api.CodeSandboxBusy, "every queued run's org container is being restarted or stopped; lease again later")
	case errors.Is(err, runner.ErrContainerBusy):
		return api.NewError(api.CodeContainerBusy, "a run of the org is live in its container, leased to this or another runner; lease again once it ends")
	case errors.Is(err, runner.ErrInvalid), errors.Is(err, runner.ErrExists):
		return api.NewError(api.CodeInvalidParams, "check the runner id, placement, org, event kinds and outcome")
	}
	return err
}

func (s *Server) runnerQueued(ctx context.Context, p *api.QueuedParams) (api.QueuedResult, error) {
	b, err := s.broker()
	if err != nil {
		return api.QueuedResult{}, err
	}
	n, err := b.Queued(ctx, runner.Placement(p.Placement), p.Org)
	if err != nil {
		return api.QueuedResult{}, runnerError(err)
	}
	return api.QueuedResult{Queued: n}, nil
}

// runnerLease leases the oldest eligible queued run. A run placed in a container is leased with
// nothing sensitive: no goal, no worktree slot and no capability token. A runner's claim of
// container placement is not checked when it leases (the host-org guard runs for host placement
// only), so the daemon hands out the goal and the slot of the run's repository only once a
// process of the run has proven, through runner.placed, that it runs in the run's org's container
// (D16, runnerPlaced).
func (s *Server) runnerLease(ctx context.Context, p *api.LeaseParams) (api.LeaseResult, error) {
	b, err := s.broker()
	if err != nil {
		return api.LeaseResult{}, err
	}
	placement := runner.Placement(p.Placement)
	if placement == "" {
		placement = runner.PlacementHost
	}
	l, ok, err := b.LeaseCompatible(ctx, p.Runner, placement, p.Org, time.Duration(p.TTLSeconds)*time.Second, p.BoundedSessions, p.PilotRouting)
	if err != nil {
		return api.LeaseResult{}, runnerError(err)
	}
	if !ok {
		return api.LeaseResult{}, nil
	}
	res := api.LeaseResult{Leased: true, Run: api.RunLease{
		ResourcePolicy: l.Policy,
		Run:            l.Run, Org: l.Org, Project: l.Project, Flight: l.Flight, Generation: l.Generation, Goal: l.Goal,
		Base: l.Base, Delivery: l.Delivery, Head: l.Head, PullRequest: l.PullRequest, Continues: l.Continues, Refresh: l.Refresh, Fence: l.Fence, ExpiresAt: l.Expires,
	}}
	if placement == runner.PlacementContainer {
		// Unproven: the goal and the slot wait for runner.placed, as the capability does.
		res.Run.Goal, res.Run.Deferred = "", true
		return res, nil
	}
	res.Run.Guidance = b.Guidance(l.Run)
	res.Run.Handoff = l.Handoff
	// A validation run gets no gateway capability at all: it reads nothing remote beyond the
	// daemon's own fetch of the pull request's head (D15). A review-only run starts no Pilot, so it
	// calls no model through the gateway either.
	if s.opts.Capabilities != nil && !l.Validation() && !l.ReviewOnly() {
		// The run's token for its org's gateway. If it cannot be issued the lease is not handed
		// out; it expires unrenewed, with no slot reserved.
		tok, err := s.issueRunCapability(ctx, l.Org, l.Run, l.Fence)
		if err != nil {
			return api.LeaseResult{}, err
		}
		res.Run.Capability = tok
	}
	wt, err := s.reserveSlot(ctx, l.Task)
	switch {
	case err != nil:
		res.Run.WorktreeState, res.Run.WorktreeError = worktree.PrepFailed, capWorktreeError(err.Error())
		res.Run.Capability = ""
	case wt != nil:
		res.Run.Worktree, res.Run.Branch, res.Run.WorktreeState = wt.Path, wt.Branch, worktree.PrepPreparing
		res.Run.Fixture = wt.Fixture
		res.Run.WorktreeDeadline = wt.Deadline.UTC()
	}
	return res, nil
}

// reserveSlot reserves t's run its checkout: a slot of its project's repository, reserved without
// running git and prepared in the background; the runner starts the work once a heartbeat or a
// slot poll reports it ready. It returns nil when the daemon keeps no worktree pool or the
// project names no repository, and an error when no slot could be reserved, which the runner
// reports by failing the run. Reserving a run's slot again returns the slot it holds.
func (s *Server) reserveSlot(ctx context.Context, t runner.Task) (*worktree.Lease, error) {
	if s.opts.Worktrees == nil {
		return nil, nil
	}
	wt, ok, err := s.opts.Worktrees.Acquire(ctx, t.Org, t.Project, t.Run, t.Base, t.Head, t.PullRequest, t.Refresh != "")
	if err != nil || !ok {
		return nil, err
	}
	return &wt, nil
}

func (s *Server) runnerHeartbeat(ctx context.Context, p *api.HeartbeatParams) (api.HeartbeatResult, error) {
	b, err := s.broker()
	if err != nil {
		return api.HeartbeatResult{}, err
	}
	evs := make([]runner.Event, 0, len(p.Events))
	for _, e := range p.Events {
		evs = append(evs, runner.Event{Seq: e.Seq, Kind: runner.EventKind(e.Kind), Text: e.Text, Question: e.Question, Hook: e.Hook,
			Tokens: runner.Tokens{Input: e.Tokens.Input, Output: e.Tokens.Output, CacheRead: e.Tokens.CacheRead, CacheWrite: e.Tokens.CacheWrite}})
	}
	beat, err := b.Heartbeat(ctx, p.Runner, p.Run, p.Fence, time.Duration(p.TTLSeconds)*time.Second, evs, p.Acked)
	if err != nil {
		return api.HeartbeatResult{}, runnerError(err)
	}
	res := api.HeartbeatResult{ExpiresAt: beat.Expires, Stop: beat.Stop, Accepted: beat.Accepted, Answer: beat.Answer, Question: beat.Question, Asking: beat.Asking}
	if s.opts.Worktrees != nil && !beat.Stop {
		ri, err := b.Run(ctx, p.Run)
		if err != nil {
			return api.HeartbeatResult{}, err
		}
		state, why, err := s.opts.Worktrees.State(ctx, ri.Org, ri.Project, ri.Run)
		if err != nil {
			return api.HeartbeatResult{}, err
		}
		res.WorktreeState, res.WorktreeError = state, capWorktreeError(why)
	}
	if s.opts.Capabilities == nil {
		return res, nil
	}
	if beat.Stop {
		return res, s.revokeRun(ctx, p.Run, p.Fence, "stopped")
	}
	if beat.Answer != "" {
		// The owner answered the question the run was parked on. The wait counts against no
		// access window: the run gets a new one, so its Pilot resumes on a token the gateway
		// accepts however long the owner took. The answer is given on each beat until the runner
		// acknowledges it, but it opens one window: the later beats renew the token within it.
		return s.capabilityWithAnswer(ctx, b, res, p, beat)
	}
	// A live lease's token is renewed on each heartbeat and the one before it rotated out, up to
	// MaxTTL from its window's start. At the cap, stop active work and let a parked run, or
	// one whose answer was lost and is asked for again, keep its lease so the owner's answer can
	// open a new window.
	tok, _, err := s.opts.Capabilities.Renew(ctx, p.Run, p.Fence)
	switch {
	case err == nil:
		res.Capability = tok
	case errors.Is(err, capability.ErrUnknown), errors.Is(err, capability.ErrRevoked):
	case errors.Is(err, capability.ErrExpired):
		if !beat.Asking && !beat.AnswerLost {
			return s.stopRunOnHeartbeat(ctx, b, res, p, runner.AccessWindowReached)
		}
	default:
		return api.HeartbeatResult{}, err
	}
	return res, nil
}

// capabilityWithAnswer answers a heartbeat that carries the owner's answer to a parked run: the
// first with a new capability, same scope, its own MaxTTL (capability.Issuer.Reissue), and each
// one that gives the same answer again with a renewal, up to that same MaxTTL. A run with no capability
// has none to give. An exhausted answer window, revoked access, or a lost lease stops the run
// without delivering the answer.
func (s *Server) capabilityWithAnswer(ctx context.Context, b *runner.Broker, res api.HeartbeatResult, p *api.HeartbeatParams, beat runner.Beat) (api.HeartbeatResult, error) {
	var tok string
	var err error
	if beat.Reissued {
		tok, _, err = s.opts.Capabilities.Renew(ctx, p.Run, p.Fence)
	} else if tok, _, err = s.opts.Capabilities.Reissue(ctx, p.Run, p.Fence, beat.Question); err == nil {
		b.MarkReissued(p.Run, p.Fence, beat.Question)
	}
	switch {
	case err == nil:
		res.Capability = tok
		return res, nil
	case errors.Is(err, capability.ErrUnknown):
		return res, nil
	case errors.Is(err, capability.ErrExpired):
		return s.stopRunOnHeartbeat(ctx, b, res, p, runner.AccessWindowReached)
	case errors.Is(err, capability.ErrRevoked):
		return s.stopRunOnHeartbeat(ctx, b, res, p, "the run's gateway access was revoked while it waited for the owner, so its answer cannot resume it: start a new run with it")
	case errors.Is(err, capability.ErrRunEnded):
		return s.stopRunOnHeartbeat(ctx, b, res, p, "the run's lease ended while it waited for the owner, so its answer cannot resume it: start a new run with it")
	default:
		return api.HeartbeatResult{}, err
	}
}

// stopRunOnHeartbeat records the reason the owner will see, withholds the answer, and drops the
// run's gateway access.
func (s *Server) stopRunOnHeartbeat(ctx context.Context, b *runner.Broker, res api.HeartbeatResult, p *api.HeartbeatParams, reason string) (api.HeartbeatResult, error) {
	if err := b.StopWith(ctx, p.Run, p.Fence, reason); err != nil {
		return api.HeartbeatResult{}, err
	}
	res.Stop, res.Answer, res.Question = true, "", ""
	return res, s.revokeRun(ctx, p.Run, p.Fence, "stopped")
}

// runnerSlot reports how a held run's worktree stands. It reads only: the fence is checked without
// renewing the lease or recording anything, so a runner may poll it often.
func (s *Server) runnerSlot(ctx context.Context, p *api.SlotParams) (api.SlotResult, error) {
	b, err := s.broker()
	if err != nil {
		return api.SlotResult{}, err
	}
	ri, err := b.Holds(ctx, p.Runner, p.Run, p.Fence)
	if err != nil {
		return api.SlotResult{}, runnerError(err)
	}
	if ri.Stop {
		// Keep the runner from starting the checkout until its heartbeat carries the stop.
		return api.SlotResult{WorktreeState: worktree.PrepPreparing}, nil
	}
	if s.opts.Worktrees == nil {
		return api.SlotResult{}, nil
	}
	state, why, err := s.opts.Worktrees.State(ctx, ri.Org, ri.Project, ri.Run)
	if err != nil {
		return api.SlotResult{}, err
	}
	return api.SlotResult{WorktreeState: state, WorktreeError: capWorktreeError(why)}, nil
}

// issueRunCapability issues a run's token for its org's gateway, bound to its lease. It covers the
// org's ordinary routes (those not reserved for the daemon or a push) and is read-only: through it
// a run reads (GET, HEAD) on those routes, within each route's own allow rules, and calls its
// model (a POST to gateway.ModelRoute's message endpoints), and writes nothing. So no forge write
// is reachable with it, whatever a shell in the run sends; the push route stays the daemon's
// (LUCY-CRED-001, LUCY-CRED-003). Every use is recorded with the run and the token's id, so model
// calls from a shell outside the harness are metered against the run.
func (s *Server) issueRunCapability(ctx context.Context, org, run string, fence int64) (string, error) {
	tok, _, err := s.opts.Capabilities.Issue(ctx, org, run, fence, s.runRoutes(org), true, 0)
	return tok, err
}

// runRoutes is the routes of org's gateway a run's token covers: its ordinary routes, those not
// reserved for the daemon or a push.
func (s *Server) runRoutes(org string) []string {
	if s.opts.Gateways == nil {
		return nil
	}
	rs, _ := s.opts.Gateways.Routes(org)
	var routes []string
	for _, r := range rs {
		if r.For == "" {
			routes = append(routes, r.Name)
		}
	}
	return routes
}

// PlacementSource is what verifies a placement token: the Sandbox provider's placement keys, and
// the org's container as it runs now.
type PlacementSource interface {
	PlacementKeys(ctx context.Context) ([]sandbox.PlacementKey, error)
	Status(ctx context.Context, org string) (sandbox.Status, error)
}

// runnerPlaced verifies a held container run's process's placement token against its org's
// Sandbox provider and records it (D16). Nothing sensitive is handed out before that: once a
// process of the run, its probe or its Pilot, is proven placed, the answer carries the run's goal
// and its worktree slot, which runner.lease withheld, and once its Pilot is placed, its
// capability. A placement that is refused, or not proven, gets none of them.
func (s *Server) runnerPlaced(ctx context.Context, p *api.PlacedParams) (api.PlacedResult, error) {
	b, err := s.broker()
	if err != nil {
		return api.PlacedResult{}, err
	}
	ri, err := b.Holds(ctx, p.Runner, p.Run, p.Fence)
	if err != nil {
		return api.PlacedResult{}, runnerError(err)
	}
	if ri.Placement != runner.PlacementContainer {
		return api.PlacedResult{}, api.FieldError(api.CodeInvalidParams, "run", "the run is not placed in a container")
	}
	var src PlacementSource
	if s.opts.Placements != nil {
		if src, err = s.opts.Placements(ri.Org); err != nil {
			return api.PlacedResult{}, err
		}
	}
	if src == nil {
		return api.PlacedResult{}, api.NewError(api.CodeUnavailable, "this daemon has no Sandbox binding open for the run's org, so no placement can be proven")
	}
	keys, err := src.PlacementKeys(ctx)
	if err != nil {
		return api.PlacedResult{}, fmt.Errorf("the placement keys could not be read: %w", err)
	}
	claims, err := sandbox.VerifyPlacement(p.Token, keys, time.Now())
	if err == nil {
		var st sandbox.Status
		if st, err = src.Status(ctx, ri.Org); err != nil {
			return api.PlacedResult{}, fmt.Errorf("the org's container could not be read: %w", err)
		}
		err = sandbox.CheckPlacement(claims, ri.Org, p.Process, st)
	}
	if err != nil {
		return api.PlacedResult{}, runnerError(fmt.Errorf("%w: %w", runner.ErrPlacementProof, err))
	}
	first, err := b.Placed(ctx, p.Runner, p.Run, p.Fence, p.Process, claims.Container, claims.ContainerStartedAt)
	if err != nil {
		return api.PlacedResult{}, runnerError(err)
	}
	res := api.PlacedResult{Container: claims.Container}
	if first || p.Process == runner.ProbeName(ri.Run) {
		// The goal comes from the run's recorded task, and the slot is the run's own: reserving it
		// again, as a retry or a restarted daemon does, returns the slot it holds.
		res.Goal, res.Guidance = ri.Goal, b.Guidance(ri.Run)
		res.Handoff, err = b.PreviousHandoff(ctx, ri.Task)
		if err != nil {
			return api.PlacedResult{}, err
		}
		wt, err := s.reserveSlot(ctx, ri.Task)
		switch {
		case err != nil:
			res.WorktreeState, res.WorktreeError = worktree.PrepFailed, capWorktreeError(err.Error())
		case wt != nil:
			res.Worktree, res.Branch, res.WorktreeState = wt.Path, wt.Branch, worktree.PrepPreparing
			res.Fixture = wt.Fixture
			res.WorktreeDeadline = wt.Deadline.UTC()
		}
	}
	if first && s.opts.Capabilities != nil && !ri.Validation() && !ri.ReviewOnly() {
		if res.Capability, err = s.issueRunCapability(ctx, ri.Org, ri.Run, ri.Fence); err != nil {
			return api.PlacedResult{}, err
		}
	}
	return res, nil
}

// revokeRun revokes run's tokens under fence and every older one, for reason, when this daemon
// issues any.
func (s *Server) revokeRun(ctx context.Context, run string, fence int64, reason string) error {
	if s.opts.Capabilities == nil {
		return nil
	}
	return s.opts.Capabilities.RevokeRun(ctx, run, fence, reason)
}

func (s *Server) runnerFinish(ctx context.Context, p *api.FinishParams) (api.FinishResult, error) {
	b, err := s.broker()
	if err != nil {
		return api.FinishResult{}, err
	}
	res := runner.Result{Outcome: runner.Outcome(p.Outcome), PR: p.PR, Reason: p.Reason, Need: p.Need, CostMicros: p.CostMicros,
		Commit: p.Commit, Branch: p.Branch, Report: p.Report, Handoff: p.Handoff, RoutingRetry: p.RoutingRetry}
	if err := b.Finish(ctx, p.Runner, p.Run, p.Fence, res); err != nil {
		return api.FinishResult{}, runnerError(err)
	}
	if err := s.revokeRun(ctx, p.Run, p.Fence, "finished"); err != nil {
		return api.FinishResult{}, err
	}
	ri, err := b.Run(ctx, p.Run)
	if err != nil {
		return api.FinishResult{}, err
	}
	if s.opts.Worktrees != nil {
		// Its slot is given back, in the background, if its work landed; otherwise it is
		// quarantined, its work kept, until the work lands or the owner discards it.
		if err := s.opts.Worktrees.Release(ctx, ri.Org, ri.Project, ri.Run); err != nil {
			s.opts.Log.Warn("could not release a run's worktree slot", "run", ri.Run, "err", err)
		}
	}
	return api.FinishResult{State: string(ri.State)}, nil
}

func (s *Server) runs(ctx context.Context, p *api.RunsParams) (api.RunsPage, error) {
	b, err := s.broker()
	if err != nil {
		return api.RunsPage{}, err
	}
	limit := p.Limit
	if limit == 0 {
		limit = api.DefaultEventsLimit
	}
	q := runner.RunQuery{After: p.After, Limit: limit, Latest: p.Latest, Live: p.Live}
	if p.Flight != "" {
		org, flight, ok := strings.Cut(p.Flight, "/")
		if !ok || org == "" || flight == "" || strings.Contains(flight, "/") {
			return api.RunsPage{}, api.FieldError(api.CodeInvalidParams, "flight", "use org/name")
		}
		q.Org, q.Flight = org, flight
	}
	if !q.Latest {
		q.Limit++ // one past the page says whether more follow
	}
	rs, err := b.SelectRuns(ctx, q)
	if err != nil {
		return api.RunsPage{}, err
	}
	page := api.RunsPage{Runs: []api.RunInfo{}, Next: p.After}
	if len(rs) > limit {
		rs, page.More = rs[:limit], true
	}
	for _, r := range rs {
		page.Runs = append(page.Runs, api.RunInfo{
			Run: r.Run, Org: r.Org, Project: r.Project, Flight: r.Flight, Generation: r.Generation,
			Routing: r.Policy.Routing, Escalated: r.RoutingEscalation.Reason != "",
			State: string(r.State), Runner: r.Runner, Placement: string(r.Placement), Fence: r.Fence,
			ExpiresAt: leasedExpiry(r), Accepted: r.Accepted, Activity: r.Activity, Asking: r.Asking,
			Stop: r.Stop, PR: r.PR, Reason: r.Reason, Position: r.QueuedSeq, CostMicros: r.CostMicros,
			Tokens: api.Tokens{Input: r.Tokens.Input, Output: r.Tokens.Output, CacheRead: r.Tokens.CacheRead, CacheWrite: r.Tokens.CacheWrite},
		})
		page.Next = r.QueuedSeq
	}
	return page, nil
}

func leasedExpiry(r runner.RunInfo) time.Time {
	if r.State != runner.StateLeased {
		return time.Time{}
	}
	return r.Expires
}

func (s *Server) runnerPermit(ctx context.Context, p *api.PermitParams) (api.PermitResult, error) {
	b, err := s.broker()
	if err != nil {
		return api.PermitResult{}, err
	}
	perm, err := b.Permit(ctx, p.Runner, p.Run, p.Fence, runner.PermitRequest{Tool: p.Tool, Kind: policy.Kind(p.Kind), Resource: p.Resource})
	if err != nil {
		return api.PermitResult{}, runnerError(err)
	}
	return api.PermitResult{Outcome: string(perm.Outcome), Rule: perm.Rule, Reason: perm.Reason}, nil
}

func (s *Server) runnerHostOrg(ctx context.Context, p *api.HostOrgParams) (api.HostOrgResult, error) {
	b, err := s.broker()
	if err != nil {
		return api.HostOrgResult{}, err
	}
	if err := b.SetHostOrg(ctx, p.Org, "owner"); err != nil {
		return api.HostOrgResult{}, runnerError(err)
	}
	return api.HostOrgResult{Org: p.Org}, nil
}

// capWorktreeError bounds the reason a slot could not be leased, as the API reports it.
func capWorktreeError(s string) string {
	if len(s) > 512 {
		return s[:512]
	}
	return s
}
