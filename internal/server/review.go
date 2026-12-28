package server

import (
	"cmp"
	"context"
	"errors"
	"regexp"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
)

// Reviews runs and reads the daemon's reviews (LUCY-VAL-003).
type Reviews interface {
	Request(ctx context.Context, ri runner.RunInfo, commit string) (state string, c review.Completed, err error)
	Status(ctx context.Context, ri runner.RunInfo, commit string) (state string, c review.Completed, err error)
}

var fullObjectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// leasedRun returns the run p names, when the caller holds its lease, and checks the commit is a
// full object id.
func (s *Server) leasedRun(ctx context.Context, p *api.PushParams) (runner.RunInfo, error) {
	if !fullObjectID.MatchString(p.Commit) {
		return runner.RunInfo{}, api.FieldError(api.CodeInvalidParams, "commit", "the commit is a full object id: 40 or 64 lower-case hex digits")
	}
	b, err := s.broker()
	if err != nil {
		return runner.RunInfo{}, err
	}
	ri, err := b.Run(ctx, p.Run)
	if err != nil {
		return runner.RunInfo{}, runnerError(err)
	}
	if ri.State != runner.StateLeased || ri.Runner != p.Runner || ri.Fence != p.Fence {
		return runner.RunInfo{}, runnerError(runner.ErrFenced)
	}
	return ri, nil
}

func (s *Server) reviewRequest(ctx context.Context, p *api.PushParams) (api.ReviewInfo, error) {
	if s.opts.Reviews == nil {
		return api.ReviewInfo{}, api.NewError(api.CodeInvalidParams, "this daemon reviews nothing")
	}
	ri, err := s.leasedRun(ctx, p)
	if err != nil {
		return api.ReviewInfo{}, err
	}
	state, c, err := s.opts.Reviews.Request(ctx, ri, p.Commit)
	if err != nil {
		if isReviewRefusal(err) {
			return api.ReviewInfo{}, api.NewError(api.CodeInvalidParams, err.Error())
		}
		return api.ReviewInfo{}, err
	}
	return reviewInfo(state, c), nil
}

func (s *Server) reviewStatus(ctx context.Context, p *api.PushParams) (api.ReviewInfo, error) {
	if s.opts.Reviews == nil {
		return api.ReviewInfo{}, api.NewError(api.CodeInvalidParams, "this daemon reviews nothing")
	}
	ri, err := s.leasedRun(ctx, p)
	if err != nil {
		return api.ReviewInfo{}, err
	}
	state, c, err := s.opts.Reviews.Status(ctx, ri, p.Commit)
	if err != nil {
		return api.ReviewInfo{}, err
	}
	return reviewInfo(state, c), nil
}

// ReviewRefusal marks a review request the daemon refuses as invalid params.
var ReviewRefusal = errors.New("review refused")

func isReviewRefusal(err error) bool { return errors.Is(err, ReviewRefusal) }

func reviewInfo(state string, c review.Completed) api.ReviewInfo {
	out := api.ReviewInfo{State: state, Findings: []api.ReviewFinding{}}
	if state != "done" {
		return out
	}
	out.Mode, out.ReusedFrom = string(cmp.Or(c.Mode, review.Full)), c.ReusedFrom
	out.Passed, out.Error, out.Blockers, out.SameFamily, out.Security = c.Passed(), c.Error, c.Blockers, c.SameFamily, c.Security
	for _, f := range c.Findings {
		out.Findings = append(out.Findings, api.ReviewFinding{Severity: f.Severity, File: f.File, Line: f.Line, Title: f.Title, Detail: f.Detail})
	}
	return out
}
