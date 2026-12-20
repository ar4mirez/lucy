package server

import (
	"context"
	"errors"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/gateway"
)

// The gateway methods serve an org's credential gateway process: its routes from the daemon's own
// config, and the recording of every request it handles, so the decision behind each credential use
// is the daemon's and every request is in the audit chain (LUCY-CRED-001, LUCY-CRED-004).

func (s *Server) noGateway() *api.Error {
	return api.NewError(api.CodeUnavailable, "this daemon records no gateway requests; restart it with the event store")
}

func (s *Server) gatewayRoutes(_ context.Context, p *api.GatewayRoutesParams) (api.GatewayRoutes, error) {
	out := api.GatewayRoutes{Org: p.Org, Routes: []api.GatewayRoute{}}
	if s.opts.Gateways == nil {
		return out, nil
	}
	routes, _ := s.opts.Gateways.Routes(p.Org)
	for _, r := range routes {
		ar := api.GatewayRoute{Name: r.Name, Upstream: r.Upstream, Credential: r.Credential, Scope: r.Scope, Header: r.Header,
			Prefix: r.Prefix, For: r.For, GitHubApp: (*api.GatewayGitHubApp)(r.GitHubApp), Allow: []api.GatewayRule{}}
		for _, rule := range r.Allow {
			ar.Allow = append(ar.Allow, api.GatewayRule{Methods: rule.Methods, Path: rule.Path})
		}
		out.Routes = append(out.Routes, ar)
	}
	return out, nil
}

func gatewayUse(p *api.GatewayUseParams) gateway.Use {
	u := gateway.Use{Route: p.Route, Method: p.Method, Path: p.Path, Upstream: p.Upstream, Capability: p.Capability}
	if p.ForgePath != "" {
		u.Forge = &gateway.ForgeUse{Path: p.ForgePath, Decision: p.ForgeDecision, HeadSHA: p.ForgeHeadSHA, Branch: p.ForgeBranch}
	}
	if p.PushRepository != "" || p.PushRef != "" || p.PushOldSHA != "" || p.PushNewSHA != "" {
		u.Push = &gateway.PushUse{Repository: p.PushRepository, Ref: p.PushRef, OldSHA: p.PushOldSHA, NewSHA: p.PushNewSHA}
	}
	return u
}

func gatewayError(err error) error {
	if errors.Is(err, gateway.ErrUnknownRoute) {
		return api.FieldError(api.CodeInvalidParams, "route", "the daemon's config has no such route for the org, or not with that upstream")
	}
	return err
}

// repeatedPoll reports whether a call only repeats, or ends the same way as, a poll of the
// daemon's own forge watcher that is already on record: it gets no api.command, as it gets no
// event of its own (gateway.StoreRecorder, LUCY-CRED-004). The daemon's forge capability is checked
// on the call that carries it; every other command is recorded.
func (s *Server) repeatedPoll(ctx context.Context, method string, params any) bool {
	if s.opts.Gateways == nil {
		return false
	}
	switch p := params.(type) {
	case *api.GatewayUseParams:
		return (method == api.MethodGwVerify || method == api.MethodGwUse) && s.opts.Gateways.Repeat(ctx, p.Org, gatewayUse(p))
	case *api.GatewayCompleteParams:
		return s.opts.Gateways.Unchanged(p.Org, gateway.Completed{DecisionSeq: p.Decision, Status: p.Status, Scrubbed: p.Scrubbed, Error: p.Error})
	}
	return false
}

func (s *Server) gatewayVerify(ctx context.Context, p *api.GatewayUseParams) (api.GatewayVerified, error) {
	if s.opts.Gateways == nil {
		return api.GatewayVerified{}, s.noGateway()
	}
	ok, err := s.opts.Gateways.Verify(ctx, p.Org, gatewayUse(p))
	if err != nil {
		return api.GatewayVerified{}, gatewayError(err)
	}
	return api.GatewayVerified{Verified: ok}, nil
}

func (s *Server) gatewayUse(ctx context.Context, p *api.GatewayUseParams) (api.GatewayDecision, error) {
	if s.opts.Gateways == nil {
		return api.GatewayDecision{}, s.noGateway()
	}
	d, err := s.opts.Gateways.Decide(ctx, p.Org, gatewayUse(p))
	if err != nil {
		return api.GatewayDecision{}, gatewayError(err)
	}
	return api.GatewayDecision{Decision: d.Seq, Cleared: d.Cleared, Rule: d.Rule, Reason: d.Reason}, nil
}

func (s *Server) gatewayDeny(ctx context.Context, p *api.GatewayDenyParams) (api.GatewayRecorded, error) {
	if s.opts.Gateways == nil {
		return api.GatewayRecorded{}, s.noGateway()
	}
	if err := s.opts.Gateways.Deny(ctx, p.Org, gateway.Denied{Route: p.Route, Method: p.Method, Path: p.Path, Reason: p.Reason}); err != nil {
		return api.GatewayRecorded{}, err
	}
	return api.GatewayRecorded{Recorded: true}, nil
}

func (s *Server) gatewayComplete(ctx context.Context, p *api.GatewayCompleteParams) (api.GatewayRecorded, error) {
	if s.opts.Gateways == nil {
		return api.GatewayRecorded{}, s.noGateway()
	}
	c := gateway.Completed{DecisionSeq: p.Decision, Status: p.Status, Scrubbed: p.Scrubbed, Error: p.Error}
	if err := s.opts.Gateways.Complete(ctx, p.Org, c); err != nil {
		return api.GatewayRecorded{}, err
	}
	return api.GatewayRecorded{Recorded: true}, nil
}
