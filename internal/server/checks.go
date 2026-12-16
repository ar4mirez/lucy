package server

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/runner"
)

func (s *Server) checkConfig(org, runway string) (check.Config, error) {
	if s.opts.Checks != nil {
		if c, ok := s.opts.Checks(org, runway); ok {
			return c, nil
		}
	}
	return check.Config{}, api.FieldError(api.CodeInvalidParams, "runway",
		"the Runway has no checks: no lucy-check binding (a CodeAnalysis AdapterBinding of type lucy-check) is in use for it, so its pull requests wait for the owner; `lucy config status` shows each binding's Checks condition")
}

func (s *Server) checksConfig(_ context.Context, p *api.ChecksParams) (api.ChecksConfig, error) {
	c, err := s.checkConfig(p.Org, p.Runway)
	if err != nil {
		return api.ChecksConfig{}, err
	}
	out := api.ChecksConfig{Org: c.Org, Runway: c.Runway, Stages: []api.CheckStage{}}
	for _, st := range c.Stages {
		out.Stages = append(out.Stages, api.CheckStage{Name: st.Name, Run: st.Run, TimeoutSeconds: int(st.Timeout / time.Second), Enforcement: st.Enforcement, Kind: st.Kind})
	}
	return out, nil
}

func (s *Server) checksLookup(ctx context.Context, p *api.ChecksLookupParams) (api.ChecksResults, error) {
	if _, err := s.checkConfig(p.Org, p.Runway); err != nil {
		return api.ChecksResults{}, err
	}
	kept, err := check.Lookup(ctx, s.opts.Store, p.Org, p.Keys)
	if err != nil {
		return api.ChecksResults{}, err
	}
	out := api.ChecksResults{Results: []api.CheckResult{}}
	for _, k := range p.Keys {
		if r, ok := kept[k]; ok {
			res := CheckResultOf(r.Result)
			res.Actor = r.Actor
			out.Results = append(out.Results, res)
		}
	}
	return out, nil
}

func (s *Server) checksRecord(ctx context.Context, p *api.ChecksRecordParams) (api.ChecksRecorded, error) {
	c, err := s.checkConfig(p.Org, p.Runway)
	if err != nil {
		return api.ChecksRecorded{}, err
	}
	caller, _ := api.CallerFrom(ctx)
	actor := caller.Actor()
	if p.Run != "" || p.Runner != "" || p.Fence != 0 {
		b, err := s.broker()
		if err != nil {
			return api.ChecksRecorded{}, err
		}
		ri, err := b.Run(ctx, p.Run)
		if err != nil || ri.State != runner.StateLeased || ri.Runner != p.Runner || ri.Fence != p.Fence || p.Runner == "" ||
			ri.Org != p.Org || ri.Project != p.Runway {
			return api.ChecksRecorded{}, api.FieldError(api.CodeInvalidParams, "run",
				"the results are not checked under a lease the runner holds on a run of this Runway")
		}
		if ri.Unplaced() {
			return api.ChecksRecorded{}, api.FieldError(api.CodePlacementProof, "run",
				"the run's placement in its org's container is not proven, so its runner records no results yet")
		}
		actor = "runner/" + p.Runner
	}
	evs := make([]eventstore.Payload, 0, len(p.Results))
	for i, ar := range p.Results {
		r := ResultOf(ar)
		if err := check.Valid(r); err != nil {
			return api.ChecksRecorded{}, api.FieldError(api.CodeInvalidParams, fmt.Sprintf("results[%d]", i), err.Error())
		}
		if !slices.ContainsFunc(c.Stages, func(st check.Stage) bool {
			return st.Name == r.Stage && st.ConfigHash() == r.Config && st.Enforcement == r.Enforcement
		}) {
			return api.ChecksRecorded{}, api.FieldError(api.CodeInvalidParams, fmt.Sprintf("results[%d]", i),
				"no stage of the Runway's checks has this name and config; run `lucy check` again")
		}
		evs = append(evs, check.Ran{Runway: p.Runway, Result: r})
	}
	if _, err := s.opts.Store.Append(ctx, check.Stream(p.Org), eventstore.AnyVersion, actor, evs...); err != nil {
		return api.ChecksRecorded{}, err
	}
	return api.ChecksRecorded{Recorded: len(evs)}, nil
}

// CheckResultOf is a result as the API carries it.
func CheckResultOf(r check.Result) api.CheckResult {
	return api.CheckResult{Stage: r.Stage, Enforcement: r.Enforcement, Tree: r.Tree, Config: r.Config, Key: r.Key, Outcome: r.Outcome,
		Exit: r.Exit, Tail: r.Tail, DurationMS: r.Duration.Milliseconds()}
}

// ResultOf is a result the API carried.
func ResultOf(r api.CheckResult) check.Result {
	return check.Result{Stage: r.Stage, Enforcement: r.Enforcement, Tree: r.Tree, Config: r.Config, Key: r.Key, Outcome: r.Outcome,
		Exit: r.Exit, Tail: r.Tail, Duration: time.Duration(r.DurationMS) * time.Millisecond}
}
