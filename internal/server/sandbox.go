package server

import (
	"context"
	"errors"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/sandbox"
)

// Containers is the daemon's guarded view of the org containers (LUCY-SBX-003): the owner's
// request to start, restart or stop one, the operations that wait on the owner, and the owner's
// confirmation of one. The daemon's implementation holds one *sandbox.Sandbox per org whose Sandbox
// binding opened; an org with none answers sandbox.ErrNoBinding, and nothing is recorded.
type Containers interface {
	Request(ctx context.Context, org string, op sandbox.Op, by sandbox.Requester) (sandbox.Result, error)
	Held(ctx context.Context) ([]sandbox.Held, error)
	Confirm(ctx context.Context, org string, op sandbox.Op, decision int64) (policy.Approval, error)
}

// maxProviderError bounds the provider's failure text the API repeats.
const maxProviderError = 512

func (s *Server) sandboxRequest(ctx context.Context, p *api.RequestParams) (api.RequestResult, error) {
	if s.opts.Containers == nil {
		return api.RequestResult{}, api.NewError(api.CodeUnavailable, "this daemon has no Sandbox binding open, so it changes no container")
	}
	if !sandbox.ValidOrg(p.Org) {
		return api.RequestResult{}, api.FieldError(api.CodeInvalidParams, "org", "name an org with a Sandbox binding")
	}
	op := sandbox.Op(p.Op)
	if !op.Valid() {
		return api.RequestResult{}, api.FieldError(api.CodeInvalidParams, "op", "the operation is up, restart or down")
	}
	// The owner asks: the only caller the authorizer lets past the admin scope. The policy engine
	// decides on the actor named here, never on the transport, so an agent's request is denied.
	by := sandbox.Requester{
		Actor:  policy.Actor{ID: sandbox.ActorOwner, Role: policy.RoleOwner},
		Inputs: []policy.Input{{Source: policy.SourceOwner, Ref: "sandbox.request"}},
	}
	res, err := s.opts.Containers.Request(ctx, p.Org, op, by)
	out := api.RequestResult{Org: p.Org, Op: p.Op, Outcome: string(res.Outcome), Rule: res.Rule, Reason: res.Reason,
		Decision: res.DecisionSeq, LiveSessions: res.LiveSessions, NeedsOwner: res.NeedsOwner, Acted: res.Acted}
	if out.LiveSessions == nil {
		out.LiveSessions = []string{}
	}
	switch {
	case err == nil:
		return out, nil
	case errors.Is(err, sandbox.ErrNoBinding):
		return api.RequestResult{}, api.FieldError(api.CodeUnavailable, "org",
			"this daemon holds no Sandbox binding that opens for this org; see `lucy config status`")
	case errors.Is(err, sandbox.ErrSessionsChanged):
		return api.RequestResult{}, api.NewError(api.CodeUnavailable, "the container's live sessions changed while this was decided; ask again")
	case res.DecisionSeq == 0:
		return api.RequestResult{}, err // nothing was decided or recorded
	}
	// Cleared and recorded, and then the provider failed (or its outcome could not be recorded):
	// the decision stands and is shown, with why it did not act.
	msg := err.Error()
	if len(msg) > maxProviderError {
		msg = msg[:maxProviderError]
	}
	out.Error = strings.ToValidUTF8(msg, "")
	return out, nil
}

func (s *Server) sandboxHeld(ctx context.Context, _ *api.NoParams) (api.HeldList, error) {
	out := api.HeldList{Held: []api.HeldOp{}}
	if s.opts.Containers == nil {
		return out, nil // no Sandbox binding open, so nothing can wait on the owner
	}
	held, err := s.opts.Containers.Held(ctx)
	if err != nil {
		return api.HeldList{}, err
	}
	for _, h := range held {
		live := h.LiveSessions
		if live == nil {
			live = []string{}
		}
		out.Held = append(out.Held, api.HeldOp{Org: h.Org, Op: string(h.Op), Decision: h.DecisionSeq,
			Outcome: string(h.Outcome), LiveSessions: live, Since: h.Since.UTC()})
	}
	return out, nil
}

func (s *Server) sandboxConfirm(ctx context.Context, p *api.ConfirmParams) (api.ConfirmResult, error) {
	if s.opts.Containers == nil {
		return api.ConfirmResult{}, api.NewError(api.CodeUnavailable,
			"this daemon has no Sandbox binding open, so no container operation waits on the owner")
	}
	if !sandbox.ValidOrg(p.Org) {
		return api.ConfirmResult{}, api.FieldError(api.CodeInvalidParams, "org", "name an org as `lucy sandbox held` shows it")
	}
	op := sandbox.Op(p.Op)
	if !op.Valid() {
		return api.ConfirmResult{}, api.FieldError(api.CodeInvalidParams, "op", "the operation is up, restart or down")
	}
	a, err := s.opts.Containers.Confirm(ctx, p.Org, op, p.Decision)
	switch {
	case errors.Is(err, sandbox.ErrNoBinding):
		return api.ConfirmResult{}, api.FieldError(api.CodeUnavailable, "org",
			"this daemon holds no Sandbox binding that opens for this org, so it acts on none of its containers")
	case errors.Is(err, sandbox.ErrNothingHeld):
		return api.ConfirmResult{}, api.FieldError(api.CodeInvalidParams, "op",
			"nothing waits on the owner for this operation; run `lucy sandbox held` to see what does")
	case errors.Is(err, sandbox.ErrStale):
		return api.ConfirmResult{}, api.FieldError(api.CodeInvalidParams, "decision",
			"a newer request replaced this decision; run `lucy sandbox held` and confirm the one shown now")
	case err != nil:
		return api.ConfirmResult{}, err
	}
	return api.ConfirmResult{Org: p.Org, Op: p.Op, Approval: a.Decision}, nil
}
