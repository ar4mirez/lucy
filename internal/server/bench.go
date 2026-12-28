package server

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/bench"
)

func (s *Server) benchImport(ctx context.Context, p *api.BenchCase) (api.BenchImported, error) {
	if s.opts.Bench == nil {
		return api.BenchImported{}, api.NewError(api.CodeInvalidParams, "this daemon records no benchmark imports")
	}
	c := bench.Case{Org: p.Org, ID: p.Case, Class: p.Class, Runway: p.Runway, Base: p.Base, Head: p.Head,
		Goal: p.Goal, Acceptance: p.Acceptance}
	for _, k := range p.Catches {
		catch := bench.Catch{File: k.File, Line: k.Line, Severity: k.Severity, Title: k.Title,
			Blocking: k.Blocking, Check: k.Check, Kind: k.Kind, Key: k.Key}
		for _, a := range k.Anchors {
			catch.Anchors = append(catch.Anchors, bench.Anchor(a))
		}
		c.Catches = append(c.Catches, catch)
	}
	for _, a := range p.Adjudications {
		c.Adjudications = append(c.Adjudications, bench.Adjudication(a))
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
	replays, err := bench.Replays(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.BenchList{}, err
	}
	comparisons, err := bench.Comparisons(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.BenchList{}, err
	}
	configs := comparisons.Configurations()
	out := api.BenchList{Cases: []api.BenchCaseInfo{}}
	for _, c := range cases {
		info := api.BenchCaseInfo{Org: c.Org, Case: c.ID, Class: c.Class, Runway: c.Runway, Head: c.Head,
			Catches: len(c.Catches), Blocking: len(c.Blocking()), Replay: "pending"}
		if r, ok := replays[c.Org+"/"+c.ID]; bench.Current(c, r, ok) {
			info.Replay, info.Findings, info.Error, info.Failure = "replayed", len(r.Findings), r.Error, r.Failure
			info.ReviewSeq = r.ReviewSeq
			if r.Error != "" {
				info.Replay = "failed"
			}
		}
		for _, config := range configs {
			r, ok := comparisons[config][c.Org+"/"+c.ID]
			if !ok {
				continue
			}
			row := api.BenchComparisonReplay{Configuration: api.BenchConfiguration(config), Replay: "pending"}
			if bench.Current(c, r.Replayed, true) {
				row.Replay, row.Model, row.ReviewSeq, row.CostTokens = "replayed", r.Model, r.ReviewSeq, r.CostTokens
				if r.Error != "" {
					row.Replay, row.Failure, row.Error = "failed", r.Failure, r.Error
				}
			}
			info.Comparisons = append(info.Comparisons, row)
		}
		out.Cases = append(out.Cases, info)
	}
	return out, nil
}

// BenchRunner replays the benchmark's cases (LUCY-VAL-008).
type BenchRunner interface {
	Run(ctx context.Context, org, class string, limit int, retryFailed bool, configs []bench.Configuration) (queued, waiting int, err error)
	Busy() (running bool, waiting int)
}

func (s *Server) benchRun(ctx context.Context, p *api.BenchRunParams) (api.BenchRun, error) {
	if s.opts.BenchRun == nil {
		return api.BenchRun{}, api.NewError(api.CodeUnavailable, "this daemon replays no benchmark cases")
	}
	configs := make([]bench.Configuration, len(p.Configurations))
	for i, config := range p.Configurations {
		configs[i] = bench.Configuration(config)
	}
	queued, waiting, err := s.opts.BenchRun.Run(ctx, p.Org, p.Class, p.Limit, p.RetryFailed, configs)
	if errors.Is(err, bench.ErrRefused) {
		return api.BenchRun{}, api.FieldError(api.CodeInvalidParams, "configurations", strings.TrimPrefix(err.Error(), "bench: refused: "))
	}
	if err != nil {
		return api.BenchRun{}, err
	}
	running, _ := s.opts.BenchRun.Busy()
	return api.BenchRun{Queued: queued, Waiting: waiting, Running: running}, nil
}

func (s *Server) benchReport(ctx context.Context, p *api.ShadowListParams) (api.BenchReport, error) {
	cases, err := bench.List(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.BenchReport{}, err
	}
	replays, err := bench.Replays(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.BenchReport{}, err
	}
	comparisons, err := bench.Comparisons(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.BenchReport{}, err
	}
	recorded, err := bench.RecordedGates(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.BenchReport{}, err
	}
	gate := func(org string) bench.RecordedGate {
		if g, ok := recorded[org]; ok {
			return g
		}
		return bench.RecordedGate{Gate: bench.DefaultGate}
	}
	out := api.BenchReport{Gates: []api.BenchGate{}, Classes: []api.BenchClass{}}
	orgs := map[string]bool{}
	for org := range recorded {
		orgs[org] = true
	}
	for _, c := range cases {
		orgs[c.Org] = true
	}
	for _, org := range slices.Sorted(maps.Keys(orgs)) {
		g := gate(org)
		out.Gates = append(out.Gates, api.BenchGate{Org: org, CaughtPercent: g.CaughtPercent, MinCaught: g.MinCaught, Seq: g.Seq})
	}
	for _, r := range bench.Report(cases, replays) {
		open, why := bench.Judge(r, gate(r.Org).Gate)
		out.Classes = append(out.Classes, api.BenchClass{Org: r.Org, Class: r.Class, Cases: r.Cases, Replayed: r.Replayed, Failed: r.Failed,
			Pending: r.Pending, Blocking: r.Blocking, Caught: r.Caught, Missed: r.MissedN, Unmeasurable: r.Unmeasurable, Misses: append([]string{}, r.Missed...),
			Extra: r.Extra, Extras: append([]string{}, r.Extras...), SameFamily: r.SameFamily, Matching: r.Matching, Why: r.Why,
			GateOpen: open, GateWhy: why, JudgmentCaught: r.JudgmentCaught, JudgmentMissed: r.JudgmentMissed,
			JudgmentCatches: append([]string{}, r.JudgmentCatches...), JudgmentMisses: append([]string{}, r.JudgmentMisses...),
			LowerSeverity: r.LowerSeverity, LowerSeverityFindings: append([]string{}, r.LowerSeverityFindings...)})
	}
	for _, r := range comparisons.Reports(cases) {
		row := api.BenchComparison{Configuration: api.BenchConfiguration(r.Configuration), Org: r.Org, Class: r.Class,
			Cases: r.Cases, Replayed: r.Replayed, Failed: r.Failed, Pending: r.Pending, Blocking: r.Blocking,
			Caught: r.Caught, Missed: r.MissedN, Misses: append([]string{}, r.Missed...), CostTokens: r.CostTokens}
		if r.Blocking > 0 {
			rate := r.Caught * 10_000 / r.Blocking
			row.CatchRateBPS = &rate
		}
		out.Comparisons = append(out.Comparisons, row)
	}
	return out, nil
}
