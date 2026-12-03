package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/shadow"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/takeover"
)

// maxRunwayName bounds one Runway name in takeover.take.
const maxRunwayName = 200

func (s *Server) takeoverTake(ctx context.Context, p *api.TakeoverParams) (api.TakeoverResult, error) {
	if s.opts.Takeovers == nil {
		return api.TakeoverResult{}, api.NewError(api.CodeUnavailable, "this daemon records no takeovers")
	}
	if !spec.ValidClass(p.Class) {
		return api.TakeoverResult{}, api.FieldError(api.CodeInvalidParams, "class", spec.ClassRule)
	}
	for i, name := range p.Runways {
		switch {
		case name == "" || len(name) > maxRunwayName || !utf8.ValidString(name):
			return api.TakeoverResult{}, api.FieldError(api.CodeInvalidParams, "runways", "each Runway is a name of 1 to 200 bytes")
		case slices.Contains(p.Runways[:i], name):
			return api.TakeoverResult{}, api.FieldError(api.CodeInvalidParams, "runways", "the Runway "+name+" is named twice")
		}
	}
	if strings.TrimSpace(p.Reason) == "" {
		return api.TakeoverResult{}, api.FieldError(api.CodeInvalidParams, "reason", "say why the class is taken over")
	}
	if shadow.LooksLikeCredential(p.Reason) {
		return api.TakeoverResult{}, api.FieldError(api.CodeInvalidParams, "reason", "the reason looks like it holds a credential; it is recorded, so leave any credential out")
	}
	shape := p.Shape
	switch shape {
	case "":
		shape = takeover.ShapeShip
	case takeover.ShapeShip, takeover.ShapeResearch, takeover.ShapeHold:
	default:
		return api.TakeoverResult{}, api.FieldError(api.CodeInvalidParams, "shape", "ship, research or hold")
	}
	posture := policy.Posture(p.Posture)
	switch posture {
	case "":
		posture = policy.PostureOwner
	case policy.PostureOwner, policy.PostureGreen, policy.PostureClient:
	default:
		return api.TakeoverResult{}, api.FieldError(api.CodeInvalidParams, "posture", "owner, green or client")
	}
	caller, _ := api.CallerFrom(ctx)
	rec, refused, err := takeover.Take(ctx, *s.opts.Takeovers, caller.Actor(), takeover.Request{Org: p.Org, Class: p.Class,
		Shape: shape, Posture: string(posture), Runways: p.Runways, Reason: p.Reason})
	switch {
	case errors.Is(err, takeover.ErrChanged):
		return api.TakeoverResult{}, api.NewError(api.CodeUnavailable, "the class's takeover record changed while its evidence was checked; take it again")
	case err != nil:
		return api.TakeoverResult{}, err
	}
	out := api.TakeoverResult{Refused: []api.TakeoverRefusal{}}
	for _, r := range refused {
		out.Refused = append(out.Refused, api.TakeoverRefusal{Check: r.Check, Runway: r.Runway, Why: r.Why})
	}
	if len(refused) == 0 {
		r := takeoverRecord(rec)
		out.Taken, out.Takeover = true, &r
	}
	return out, nil
}

func (s *Server) takeoverList(ctx context.Context, p *api.TakeoverListParams) (api.TakeoverList, error) {
	recs, err := takeover.List(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.TakeoverList{}, err
	}
	out := api.TakeoverList{Version: api.TakeoverListVersion, Takeovers: []api.TakeoverRecord{}}
	for _, r := range recs {
		out.Takeovers = append(out.Takeovers, takeoverRecord(r))
	}
	return out, nil
}

func takeoverRecord(r takeover.Record) api.TakeoverRecord {
	ev := r.Evidence
	out := api.TakeoverRecord{Org: r.Org, Class: r.Class, State: r.State, Why: r.Why, Shape: r.Shape, Posture: r.Posture,
		Runways: []api.TakeoverRunway{}, Reason: r.Reason, TakenBy: r.TakenBy, TakenAt: r.TakenAt.UTC(), TakenSeq: r.TakenSeq,
		ChangedBy: r.ChangedBy, ChangedAt: r.ChangedAt.UTC(), ChangedSeq: r.ChangedSeq,
		Evidence: api.TakeoverEvidence{
			Shadow: api.TakeoverShadow{Tasks: ev.Shadow.Tasks, Matching: ev.Shadow.Matching, Stricter: ev.Shadow.Stricter,
				Different: ev.Shadow.Different, Looser: ev.Shadow.Looser, NotReplayed: ev.Shadow.NotReplayed, Failed: ev.Shadow.Failed,
				Verdict: ev.Shadow.Verdict},
			Bench: api.TakeoverBench{Cases: ev.Bench.Cases, Blocking: ev.Bench.Blocking, Caught: ev.Bench.Caught,
				CaughtPercent: ev.Bench.CaughtPercent, MinCaught: ev.Bench.MinCaught, Open: ev.Bench.Open},
			Sandbox: api.TakeoverSandbox{Binding: ev.Sandbox.Binding, Type: ev.Sandbox.Type},
		}}
	for _, rw := range r.Runways {
		out.Runways = append(out.Runways, api.TakeoverRunway{Name: rw.Name, Repository: rw.Repository, Remote: rw.Remote,
			Branch: rw.Branch, Posture: rw.Posture, RequiredChecks: append([]string{}, rw.RequiredChecks...)})
	}
	return out
}

func (s *Server) takeoverHandback(ctx context.Context, p *api.HandbackParams) (api.HandbackResult, error) {
	if s.opts.Handback == nil {
		return api.HandbackResult{}, api.NewError(api.CodeUnavailable, "this daemon cannot hand back a class")
	}
	if !spec.ValidClass(p.Class) {
		return api.HandbackResult{}, api.FieldError(api.CodeInvalidParams, "class", spec.ClassRule)
	}
	caller, _ := api.CallerFrom(ctx)
	out, err := s.opts.Handback(ctx, p.Org, p.Class, caller.Actor())
	if errors.Is(err, takeover.ErrNeverHeld) {
		return api.HandbackResult{}, api.FieldError(api.CodeInvalidParams, "class", err.Error())
	}
	return out, err
}
