package runner

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/policy"
)

// Remote is the Protocol over the daemon's API: what `lucy runner` speaks, on this machine's
// socket now and, from inside an org container, on the socket berth mounts there
// (TODO(LUCY-RUN-001): the container mount and per-runner credentials, m1 steps 3 and 4).
type Remote struct {
	Client       *client.Client
	PilotRouting bool
}

var _ Protocol = Remote{}

// remoteError maps the API's fenced, sandbox_busy, container_busy, runner_org, host_org,
// placement_proof and invalid params errors back to ErrFenced, ErrSandboxBusy, ErrContainerBusy,
// ErrRunnerOrg, ErrHostOrg, ErrPlacementProof and ErrInvalid.
func remoteError(err error) error {
	var ae *api.Error
	if errors.As(err, &ae) {
		switch ae.Code {
		case api.CodeFenced:
			return errors.Join(ErrFenced, err)
		case api.CodeSandboxBusy:
			return errors.Join(ErrSandboxBusy, err)
		case api.CodeContainerBusy:
			return errors.Join(ErrContainerBusy, err)
		case api.CodeRunnerOrg:
			return errors.Join(ErrRunnerOrg, err)
		case api.CodeHostOrg:
			return errors.Join(ErrHostOrg, err)
		case api.CodePlacementProof:
			return errors.Join(ErrPlacementProof, err)
		case api.CodeInvalidParams:
			return errors.Join(ErrInvalid, err)
		}
	}
	return err
}

func seconds(d time.Duration) int { return int(d / time.Second) }

// Placed implements Placer: runner.placed.
func (r Remote) Placed(ctx context.Context, runner, run string, fence int64, process, token string) (string, string, error) {
	res, err := r.Client.RunnerPlaced(ctx, api.PlacedParams{Runner: runner, Run: run, Fence: fence, Process: process, Token: token})
	if err != nil {
		return "", "", remoteError(err)
	}
	return res.Container, res.Capability, nil
}

// Probed implements Placer: runner.placed for the run's probe, whose answer carries the run's goal
// and worktree, which runner.lease withheld.
func (r Remote) Probed(ctx context.Context, runner, run string, fence int64, token string) (Released, error) {
	res, err := r.Client.RunnerPlaced(ctx, api.PlacedParams{Runner: runner, Run: run, Fence: fence, Process: ProbeName(run), Token: token})
	if err != nil {
		return Released{}, remoteError(err)
	}
	return Released{Container: res.Container, Goal: res.Goal, Guidance: res.Guidance, Handoff: res.Handoff, Worktree: res.Worktree, Fixture: res.Fixture, Branch: res.Branch,
		WorktreeState: res.WorktreeState, WorktreeError: res.WorktreeError, WorktreeDeadline: res.WorktreeDeadline}, nil
}

var _ Placer = Remote{}

// Queued implements Protocol.
func (r Remote) Queued(ctx context.Context, placement Placement, org string) (int, error) {
	res, err := r.Client.RunnerQueued(ctx, api.QueuedParams{Placement: string(placement), Org: org})
	return res.Queued, err
}

// Lease implements Protocol.
func (r Remote) Lease(ctx context.Context, runner string, placement Placement, org string, ttl time.Duration) (Lease, bool, error) {
	res, err := r.Client.RunnerLease(ctx, api.LeaseParams{Runner: runner, Placement: string(placement), Org: org, TTLSeconds: seconds(ttl), BoundedSessions: true, PilotRouting: r.PilotRouting})
	if err != nil || !res.Leased {
		return Lease{}, false, remoteError(err)
	}
	l := res.Run
	return Lease{
		Policy: l.ResourcePolicy,
		Task: Task{Run: l.Run, Org: l.Org, Project: l.Project, Flight: l.Flight, Generation: l.Generation,
			Goal: l.Goal, Base: l.Base, Delivery: l.Delivery, Head: l.Head, PullRequest: l.PullRequest, Continues: l.Continues,
			Refresh: l.Refresh},
		Runner: runner, Fence: l.Fence, Expires: l.ExpiresAt, Capability: l.Capability, Guidance: l.Guidance, Handoff: l.Handoff, Deferred: l.Deferred,
		Worktree: l.Worktree, Fixture: l.Fixture, Branch: l.Branch, WorktreeState: l.WorktreeState, WorktreeError: l.WorktreeError,
		WorktreeDeadline: l.WorktreeDeadline,
	}, true, nil
}

// Heartbeat implements Protocol.
func (r Remote) Heartbeat(ctx context.Context, runner, run string, fence int64, ttl time.Duration, events []Event, acked string) (Beat, error) {
	p := api.HeartbeatParams{Runner: runner, Run: run, Fence: fence, TTLSeconds: seconds(ttl), Acked: acked}
	for _, e := range events {
		p.Events = append(p.Events, api.RunEvent{Seq: e.Seq, Kind: string(e.Kind), Text: e.Text, Question: e.Question, Hook: e.Hook,
			Tokens: api.Tokens{Input: e.Tokens.Input, Output: e.Tokens.Output, CacheRead: e.Tokens.CacheRead, CacheWrite: e.Tokens.CacheWrite}})
	}
	res, err := r.Client.RunnerHeartbeat(ctx, p)
	if err != nil {
		return Beat{}, remoteError(err)
	}
	return Beat{Expires: res.ExpiresAt, Stop: res.Stop, Accepted: res.Accepted, Answer: res.Answer, Question: res.Question, Asking: res.Asking,
		Capability: res.Capability, WorktreeState: res.WorktreeState, WorktreeError: res.WorktreeError}, nil
}

// Slot implements SlotReader.
func (r Remote) Slot(ctx context.Context, runner, run string, fence int64) (state, why string, err error) {
	res, err := r.Client.RunnerSlot(ctx, api.SlotParams{Runner: runner, Run: run, Fence: fence})
	if err != nil {
		return "", "", remoteError(err)
	}
	return res.WorktreeState, res.WorktreeError, nil
}

// Finish implements Protocol.
func (r Remote) Finish(ctx context.Context, runner, run string, fence int64, res Result) error {
	_, err := r.Client.RunnerFinish(ctx, api.FinishParams{Runner: runner, Run: run, Fence: fence,
		Outcome: string(res.Outcome), PR: res.PR, Reason: capText(res.Reason), Need: res.Need, CostMicros: res.CostMicros,
		Commit: res.Commit, Branch: res.Branch, Report: res.Report, Handoff: res.Handoff, RoutingRetry: res.RoutingRetry})
	return remoteError(err)
}

// Permit implements Permitter.
func (r Remote) Permit(ctx context.Context, runner, run string, fence int64, p PermitRequest) (Permission, error) {
	res, err := r.Client.RunnerPermit(ctx, api.PermitParams{Runner: runner, Run: run, Fence: fence, Tool: p.Tool,
		Kind: string(p.Kind), Resource: p.Resource})
	if err != nil {
		return Permission{}, remoteError(err)
	}
	return Permission{Outcome: policy.Outcome(res.Outcome), Rule: res.Rule, Reason: res.Reason}, nil
}

var (
	_ Permitter  = Remote{}
	_ SlotReader = Remote{}
	_ Permitter  = (*Broker)(nil)
)

// RequestPush implements Pusher: push.request.
func (r Remote) RequestPush(ctx context.Context, runner, run string, fence int64, commit string) (PushDecision, error) {
	var d api.PushDecision
	if err := r.Client.Call(ctx, api.MethodPushReq, api.PushParams{Runner: runner, Run: run, Fence: fence, Commit: commit}, &d); err != nil {
		return PushDecision{}, remoteError(err)
	}
	out := PushDecision{Cleared: d.Cleared, Branch: d.Branch, Commit: d.Commit, Reason: d.Reason, FixtureRemote: d.FixtureRemote}
	if d.Push != (api.PushTransport{}) {
		out.Push = &d.Push
	}
	for _, g := range d.Gates {
		if !g.Passed {
			out.Failed = append(out.Failed, g.Name+": "+g.Why)
		}
	}
	return out, nil
}

// RequestProof implements Prover: proof.request.
func (r Remote) RequestProof(ctx context.Context, runner, run string, fence int64, commit string) (PushDecision, error) {
	var d api.PushDecision
	if err := r.Client.Call(ctx, api.MethodProofReq, api.ProofReqParams{Runner: runner, Run: run, Fence: fence, Commit: commit}, &d); err != nil {
		return PushDecision{}, remoteError(err)
	}
	out := PushDecision{Cleared: d.Cleared, Commit: d.Commit, Reason: d.Reason}
	for _, g := range d.Gates {
		if !g.Passed {
			out.Failed = append(out.Failed, g.Name+": "+g.Why)
		}
	}
	return out, nil
}

// RequestReview implements Reviewer: review.request.
func (r Remote) RequestReview(ctx context.Context, runner, run string, fence int64, commit string) (Review, error) {
	return r.review(ctx, api.MethodRevReq, runner, run, fence, commit)
}

// ReviewStatus implements Reviewer: review.status.
func (r Remote) ReviewStatus(ctx context.Context, runner, run string, fence int64, commit string) (Review, error) {
	return r.review(ctx, api.MethodRevStatus, runner, run, fence, commit)
}

func (r Remote) review(ctx context.Context, method, runner, run string, fence int64, commit string) (Review, error) {
	var info api.ReviewInfo
	err := r.Client.Call(ctx, method, api.PushParams{Runner: runner, Run: run, Fence: fence, Commit: commit}, &info)
	var ae *api.Error
	if errors.As(err, &ae) && ae.Code == api.CodeInvalidParams && ae.Data != nil && strings.Contains(ae.Data.Help, "no lucy-review binding") {
		return Review{}, ErrNoReviewer
	}
	if errors.As(err, &ae) && ae.Code == api.CodeInvalidParams {
		return Review{}, errors.Join(ErrReviewRefused, err)
	}
	if err != nil {
		return Review{}, remoteError(err)
	}
	out := Review{State: info.State, Passed: info.Passed, Error: info.Error, Blockers: info.Blockers}
	for _, f := range info.Findings {
		out.Findings = append(out.Findings, ReviewFinding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Detail: f.Detail})
	}
	return out, nil
}
