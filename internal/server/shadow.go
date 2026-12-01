package server

import (
	"context"
	"errors"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/shadow"
)

func (s *Server) shadowImport(ctx context.Context, p *api.ShadowTask) (api.ShadowImported, error) {
	if s.opts.Shadow == nil {
		return api.ShadowImported{}, api.NewError(api.CodeInvalidParams, "this daemon records no shadow imports")
	}
	t := shadow.Task{Org: p.Org, ID: p.Task, Class: p.Class, Goal: p.Goal, Repository: p.Repository, Posture: p.Posture}
	for _, a := range p.Actions {
		t.Actions = append(t.Actions, shadow.Action{At: a.At.UTC(), Action: a.Action, Text: a.Text, By: a.By, Checks: a.Checks})
	}
	caller, _ := api.CallerFrom(ctx)
	out, err := s.opts.Shadow.Import(ctx, caller.Actor(), t)
	switch {
	case errors.Is(err, shadow.ErrUnknownOrg):
		return api.ShadowImported{}, api.FieldError(api.CodeInvalidParams, "org", "the daemon's config has no admitted Airspace for this org")
	case errors.Is(err, shadow.ErrConflict):
		return api.ShadowImported{}, api.FieldError(api.CodeInvalidParams, "task",
			"a task with this id was imported before with other contents; give it a new id")
	case errors.Is(err, shadow.ErrRefused):
		return api.ShadowImported{}, api.NewError(api.CodeInvalidParams, strings.TrimPrefix(err.Error(), "shadow: refused: "))
	case err != nil:
		return api.ShadowImported{}, err
	}
	res := api.ShadowImported{Org: t.Org, Task: t.ID, Outcome: string(out)}
	if s.opts.Shadow.ReplayDir != "" {
		r, err := s.opts.Shadow.ReplayTask(ctx, caller.Actor(), t.Org, t.ID, 0)
		switch {
		case err != nil:
			s.opts.Log.Warn("a shadow task was recorded but not replayed", "org", t.Org, "task", t.ID, "err", err)
			res.ReplayError = "the task is recorded, but it could not be replayed; `lucy shadow replay` tries again"
		case r.Failed != "":
			res.ReplayError = r.Failed + "; it is recorded as failed and skipped; `lucy shadow replay --retry-failed` tries it again"
		}
		res.Verdict = r.Verdict
	}
	return res, nil
}

func (s *Server) shadowReplay(ctx context.Context, p *api.ShadowReplayParams) (api.ShadowReplayed, error) {
	if s.opts.Shadow == nil || s.opts.Shadow.ReplayDir == "" {
		return api.ShadowReplayed{}, api.NewError(api.CodeInvalidParams, "this daemon replays no shadow tasks")
	}
	caller, _ := api.CallerFrom(ctx)
	n, failed, left, err := s.opts.Shadow.ReplayAll(ctx, caller.Actor(), p.Org, shadow.ReplayBatch, p.RetryFailedBefore)
	if err != nil {
		return api.ShadowReplayed{}, err
	}
	out := api.ShadowReplayed{Replayed: n, Remaining: left}
	for _, f := range failed {
		out.Failed = append(out.Failed, api.ShadowFailure{Org: f.Org, Task: f.Task, Reason: f.Reason})
	}
	return out, nil
}

func (s *Server) shadowReport(ctx context.Context, p *api.ShadowListParams) (api.ShadowReport, error) {
	classes, tasks, err := shadow.Report(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.ShadowReport{}, err
	}
	out := api.ShadowReport{Classes: []api.ShadowClass{}, Tasks: []api.ShadowTaskReport{}}
	for _, c := range classes {
		out.Classes = append(out.Classes, api.ShadowClass{Org: c.Org, Class: c.Class, Tasks: c.Tasks, Matching: c.Counts[shadow.Matching],
			Stricter: c.Counts[shadow.Stricter], Different: c.Counts[shadow.Different], Looser: c.Counts[shadow.Looser],
			NotReplayed: c.NotReplayed, Failed: c.Failed, Verdict: c.Verdict, Blocked: c.Blocked})
	}
	for _, t := range tasks {
		tr := api.ShadowTaskReport{Org: t.Org, Class: t.Class, Task: t.Task, Verdict: t.Verdict, Failed: t.Failed, Points: []api.ShadowPoint{}}
		for _, pt := range t.Points {
			tr.Points = append(tr.Points, api.ShadowPoint{Kind: pt.Kind, Index: pt.Index, Old: pt.Old, Lucy: pt.Lucy, Verdict: pt.Verdict})
		}
		out.Tasks = append(out.Tasks, tr)
	}
	return out, nil
}

func (s *Server) shadowList(ctx context.Context, p *api.ShadowListParams) (api.ShadowList, error) {
	rows, err := shadow.List(ctx, s.opts.Store, p.Org)
	if err != nil {
		return api.ShadowList{}, err
	}
	out := api.ShadowList{Tasks: []api.ShadowTaskInfo{}}
	for _, r := range rows {
		out.Tasks = append(out.Tasks, api.ShadowTaskInfo{Org: r.Org, Task: r.Task, Class: r.Class, Posture: r.Posture, Actions: r.Actions, Seq: r.Seq})
	}
	return out, nil
}
