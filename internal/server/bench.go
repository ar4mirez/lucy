package server

import (
	"context"
	"errors"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/bench"
)

func (s *Server) benchImport(ctx context.Context, p *api.BenchCase) (api.BenchImported, error) {
	if s.opts.Bench == nil {
		return api.BenchImported{}, api.NewError(api.CodeInvalidParams, "this daemon records no benchmark imports")
	}
	c := bench.Case{Org: p.Org, ID: p.Case, Class: p.Class, Runway: p.Runway, Base: p.Base, Head: p.Head}
	for _, k := range p.Catches {
		c.Catches = append(c.Catches, bench.Catch{File: k.File, Line: k.Line, Severity: k.Severity, Title: k.Title, Blocking: k.Blocking})
	}
	caller, _ := api.CallerFrom(ctx)
	out, err := s.opts.Bench.Import(ctx, caller.Actor(), c)
	var nc *bench.NoCommitError
	switch {
	case errors.Is(err, bench.ErrUnknownOrg):
		return api.BenchImported{}, api.FieldError(api.CodeInvalidParams, "org", "the daemon's config has no admitted Airspace for this org")
	case errors.Is(err, bench.ErrConflict):
		return api.BenchImported{}, api.FieldError(api.CodeInvalidParams, "case", "a case with this id was imported before with other contents; give it a new id")
	case errors.Is(err, bench.ErrUnknownRunway):
		return api.BenchImported{}, api.FieldError(api.CodeInvalidParams, "runway", "the org has no Runway "+c.Runway)
	case errors.As(err, &nc):
		return api.BenchImported{}, api.FieldError(api.CodeInvalidParams, nc.Field,
			"lucy's clone of the Runway's repository does not hold the case's "+nc.Field+" commit: "+nc.Err.Error()+"; lucy fetches nothing for the benchmark")
	case errors.Is(err, bench.ErrRefused):
		return api.BenchImported{}, api.NewError(api.CodeInvalidParams, strings.TrimPrefix(err.Error(), "bench: refused: "))
	case err != nil:
		return api.BenchImported{}, err
	}
	return api.BenchImported{Org: c.Org, Case: c.ID, Outcome: string(out), Blocking: len(c.Blocking())}, nil
}

func (s *Server) benchList(ctx context.Context, p *api.ShadowListParams) (api.BenchList, error) {
	cases, err := bench.List(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.BenchList{}, err
	}
	out := api.BenchList{Cases: []api.BenchCaseInfo{}}
	for _, c := range cases {
		out.Cases = append(out.Cases, api.BenchCaseInfo{Org: c.Org, Case: c.ID, Class: c.Class, Runway: c.Runway, Head: c.Head,
			Catches: len(c.Catches), Blocking: len(c.Blocking())})
	}
	return out, nil
}
