package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/runner"
)

// attachPoll is how often attach.read looks for a new event while it waits.
const attachPoll = 200 * time.Millisecond

// attachMargin is how long before the call's own deadline a waiting attach.read answers with its
// page, so a quiet run ends the wait with a page and never with a timeout.
const attachMargin = 500 * time.Millisecond

// attachLimit is the most events one attach.read returns.
const attachLimit = 100

// attach answers attach.read: a run's session, for lucy attach (LUCY-VIEW-001). It only reads the
// run's stream and its projection, so a viewer that comes and goes never touches the session.
func (s *Server) attach(ctx context.Context, p *api.AttachParams) (api.AttachPage, error) {
	b, err := s.broker()
	if err != nil {
		return api.AttachPage{}, err
	}
	org, run, ok := strings.Cut(p.Run, "/")
	if !ok || org == "" || run == "" {
		return api.AttachPage{}, api.FieldError(api.CodeInvalidParams, "run", "name a run as <org>/<run>, for example acme/f1#2")
	}
	deadline := time.Now().Add(time.Duration(p.WaitMS) * time.Millisecond)
	if d, ok := ctx.Deadline(); ok && d.Add(-attachMargin).Before(deadline) {
		deadline = d.Add(-attachMargin)
	}
	after := p.AfterSeq
	for {
		ri, err := b.Run(ctx, run)
		if err != nil {
			return api.AttachPage{}, runnerError(err)
		}
		if ri.Org != org {
			return api.AttachPage{}, runnerError(runner.ErrNoRun)
		}
		evs, err := s.opts.Store.ReadStreamAfter(ctx, runner.Stream(org, run), after, attachLimit)
		if err != nil {
			return api.AttachPage{}, err
		}
		page := attachPage(p.Run, after, ri, evs)
		// Events a viewer is not shown (the run queued, leased, renewed) move the page on but do
		// not end the wait.
		if len(page.Events) > 0 || len(evs) == attachLimit || page.Final || !time.Now().Before(deadline) {
			return page, nil
		}
		after = page.Next
		select {
		case <-ctx.Done():
			return api.AttachPage{}, ctx.Err()
		case <-time.After(min(attachPoll, time.Until(deadline))):
		}
	}
}

func attachPage(run string, after int64, ri runner.RunInfo, evs []eventstore.Event) api.AttachPage {
	page := api.AttachPage{Run: run, Flight: ri.Flight, State: string(ri.State), Final: ri.State.Final() && len(evs) < attachLimit,
		Asking: ri.Asking, Events: []api.AttachEvent{}, Next: after}
	if ri.Asking {
		page.Question = ri.Question
	}
	if page.Final {
		page.Reason = ri.Reason
	}
	for _, e := range evs {
		if k, text, ok := attachEvent(e); ok {
			page.Events = append(page.Events, api.AttachEvent{Seq: e.Seq, Time: e.Time, Kind: k, Text: text})
		}
		page.Next = e.Seq
	}
	return page
}

// attachEvent is what a viewer shows of one event on a run's stream: what the run streamed, as
// it streamed it, or lucy's word on what the daemon recorded about the run.
func attachEvent(e eventstore.Event) (kind, text string, ok bool) {
	switch e.Type {
	case (runner.Streamed{}).EventType():
		var s runner.Streamed
		if json.Unmarshal(e.Payload, &s) != nil {
			return "", "", false
		}
		if s.Kind == runner.KindHook {
			return string(s.Kind), s.Hook, true
		}
		if s.Kind == runner.KindUsage {
			return string(s.Kind), fmt.Sprintf("%d input, %d output tokens", s.Tokens.Input, s.Tokens.Output), true
		}
		return string(s.Kind), s.Text, true
	case (runner.Answered{}).EventType():
		return "lucy", "the owner answered the question", true
	case (runner.StopRequested{}).EventType():
		return "lucy", "a stop was requested", true
	case (runner.Finished{}).EventType():
		var f runner.Finished
		if json.Unmarshal(e.Payload, &f) != nil {
			return "lucy", "the run finished", true
		}
		t := "the run finished: " + string(f.Outcome)
		if f.Reason != "" {
			t += ": " + f.Reason
		}
		return "lucy", t, true
	case (runner.Expired{}).EventType():
		return "lucy", "the run's lease expired", true
	case (runner.Replaced{}).EventType():
		var r runner.Replaced
		_ = json.Unmarshal(e.Payload, &r) // an undecodable one still says it was replaced
		return "lucy", "the run was replaced by " + r.By, true
	}
	return "", "", false
}
