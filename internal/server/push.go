package server

import (
	"context"
	"errors"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/runner"
)

// pushRequest decides a leased run's push on facts the daemon gathers itself, records the decision,
// and records a cleared push on the run (LUCY-VAL-005).
func (s *Server) pushRequest(ctx context.Context, p *api.PushParams) (api.PushDecision, error) {
	if !objectID(p.Commit) {
		return api.PushDecision{}, api.FieldError(api.CodeInvalidParams, "commit", "name the commit as a full object id: 40 or 64 lowercase hex digits")
	}
	b, err := s.broker()
	if err != nil {
		return api.PushDecision{}, err
	}
	ri, err := b.Run(ctx, p.Run)
	if err != nil {
		return api.PushDecision{}, runnerError(err)
	}
	if ri.State != runner.StateLeased || ri.Runner != p.Runner || ri.Fence != p.Fence {
		return api.PushDecision{}, runnerError(runner.ErrFenced)
	}
	req := policy.Request{Actor: policy.Actor{ID: "daemon", Role: policy.RoleDaemon}, Kind: policy.KindPush,
		Target: policy.Target{Org: ri.Org, Project: ri.Project},
		Inputs: []policy.Input{{Source: policy.SourceConfig, Ref: "runway/" + ri.Org + "/" + ri.Project}, {Source: policy.SourceTask, Ref: "run/" + ri.Run}}}
	var facts policy.Facts
	var d policy.Decision
	branch := ""
	switch {
	case ri.Research():
		// A research run delivers a report: its push is decided on that alone (push.delivery), and
		// no push gate runs for it (LUCY-SPEC-012).
		facts.Research = true
	case s.opts.PushFacts == nil:
		d = policy.Refuse(req, "this daemon gathers no push facts")
	default:
		if branch, facts, err = s.opts.PushFacts(ctx, ri, p.Commit); err != nil {
			s.opts.Log.Warn("push facts unavailable; denying", "run", ri.Run, "err", err)
			facts, d = policy.Facts{}, policy.Refuse(req, "the daemon could not gather the push facts")
		}
	}
	req.Target.Resource = branch
	if branch == "" {
		req.Target.Resource = "(none)"
	}
	if d.Outcome == "" {
		d = policy.Evaluate(req, facts)
	}
	rec := policy.NewRecord(req, facts, d)
	evs, err := s.opts.Store.Append(ctx, policy.Stream, eventstore.AnyVersion, "daemon", rec)
	if err != nil {
		return api.PushDecision{}, err // unrecorded, so it authorizes nothing
	}
	out := api.PushDecision{Decision: evs[0].Seq, Reason: d.Reason, Gates: []api.PushGate{}}
	for _, g := range facts.Gates {
		out.Gates = append(out.Gates, api.PushGate{Name: g.Name, Passed: g.Passed, Why: g.Why})
	}
	if d.Outcome != policy.Cleared {
		return out, nil
	}
	if s.opts.Proofs == nil {
		out.Reason = "this daemon signs no proofs, so it clears no push"
		return out, nil
	}
	if err := s.opts.Proofs.Sign(ctx, ri, facts.HeadSHA, branch, evs[0].Seq, facts, rec.FactsSHA256); err != nil {
		s.opts.Log.Warn("a cleared push's proof was not signed; nothing is cleared", "run", ri.Run, "err", err)
		out.Reason = "the proof could not be signed, so nothing is cleared: " + err.Error()
		return out, nil
	}
	if err := b.ClearPush(ctx, p.Runner, p.Run, p.Fence, facts.HeadSHA, branch, evs[0].Seq); err != nil {
		if errors.Is(err, runner.ErrFenced) || errors.Is(err, runner.ErrNoRun) {
			return api.PushDecision{}, runnerError(err)
		}
		return api.PushDecision{}, err
	}
	out.Cleared, out.Branch, out.Commit = true, branch, facts.HeadSHA
	return out, nil
}

// objectID reports whether s is a full git object id: 40 (SHA-1) or 64 (SHA-256) lowercase hex digits.
func objectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
