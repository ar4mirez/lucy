package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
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
		return api.AttachPage{}, api.FieldError(api.CodeInvalidParams, "run", "name a run as <org>/<run>, for example acme/f1#2, or a flight as <org>/<flight> for its live or latest run")
	}
	run, err = s.resolveRun(ctx, b, org, runner.NormalizeRunSeparator(run))
	if err != nil {
		return api.AttachPage{}, err
	}
	full := org + "/" + run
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
		page := attachPage(full, after, ri, evs)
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

// resolveRun returns the id of the run that name, the part of a run's id after the org, stands for:
// a run id (flight#n) as it is; a flight's name as its live run, or its latest when none is live.
// A run that does not exist is refused with the flight's runs and what its next one waits on.
func (s *Server) resolveRun(ctx context.Context, b *runner.Broker, org, name string) (string, error) {
	flight, _, hasRun := strings.Cut(name, "#")
	if hasRun {
		if _, err := b.Run(ctx, name); err == nil {
			return name, nil
		} else if !errors.Is(err, runner.ErrNoRun) {
			return "", runnerError(err)
		}
	}
	runs, err := b.FlightRuns(ctx, org, flight)
	if err != nil {
		return "", err
	}
	if !hasRun && len(runs) > 0 {
		pick := runs[len(runs)-1]
		for _, ri := range runs {
			if !ri.State.Final() {
				pick = ri
			}
		}
		return pick.Run, nil
	}
	return "", api.FieldError(api.CodeInvalidParams, "run", s.noSuchRun(org, name, flight, runs))
}

// noSuchRun says why a run is not there: the runs its flight has, and what the next one waits on.
func (s *Server) noSuchRun(org, name string, flight string, runs []runner.RunInfo) string {
	var info *api.FlightInfo
	if s.opts.Flights != nil {
		for _, f := range s.opts.Flights() {
			if f.Org == org && f.Name == flight {
				info = &f
				break
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "no such run %s/%s", org, name)
	switch {
	case info == nil && len(runs) == 0:
		b.WriteString(": no Flight of that name has a run; `lucy flights` lists the Flights")
		return b.String()
	case len(runs) == 0:
		fmt.Fprintf(&b, "; Flight %s/%s has no run yet", org, flight)
	default:
		ids := make([]string, len(runs))
		for i, ri := range runs {
			ids[i] = fmt.Sprintf("%s/%s (%s)", org, ri.Run, ri.State)
		}
		fmt.Fprintf(&b, "; the Flight's runs are %s", strings.Join(ids, ", "))
	}
	if info != nil {
		fmt.Fprintf(&b, "; %s", nextRun(*info, len(runs)+1))
	}
	return b.String()
}

// nextRun says when a flight's next run, number n, will exist, from the flight's state.
func nextRun(f api.FlightInfo, n int) string {
	switch {
	case strings.HasPrefix(f.Waiting, "resource policy"):
		return fmt.Sprintf("run %d stays queued: %s", n, f.Waiting)
	case f.Waiting != "":
		return fmt.Sprintf("run %d is queued and waits on you to start a runner for the org", n)
	case f.State == "asking":
		return fmt.Sprintf("run %d starts once its Pilot's question is answered (`lucy questions`)", n)
	case f.State == "holding":
		return fmt.Sprintf("run %d may follow once you decide its hold (`lucy decisions`)", n)
	case f.State == "dispatched":
		return fmt.Sprintf("run %d is queued", n)
	case f.State == "flying" || f.State == "review":
		return fmt.Sprintf("run %d exists only if the current one ends and the Tower starts another", n)
	case f.State != "":
		return fmt.Sprintf("the Flight is %s: no further run starts", f.State)
	}
	return fmt.Sprintf("the Tower does not fly the Flight, so run %d is not queued", n)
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
	case (resourcepolicy.Decision{}).EventType():
		var d resourcepolicy.Decision
		if json.Unmarshal(e.Payload, &d) != nil {
			return "", "", false
		}
		text := "resource policy: " + d.Summary()
		if d.Usage != nil {
			text += fmt.Sprintf(", daily %d/%d tokens, weekly %d/%d tokens",
				d.Usage.Daily.Used, d.Usage.Daily.Limit, d.Usage.Weekly.Used, d.Usage.Weekly.Limit)
		}
		return "lucy", text, true
	case (runner.RoutingEscalation{}).EventType():
		var escalation runner.RoutingEscalation
		if json.Unmarshal(e.Payload, &escalation) == nil {
			return "lucy", "Pilot retry at " + escalation.To.String() + " after " + escalation.Reason, true
		}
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
		var sr runner.StopRequested
		if json.Unmarshal(e.Payload, &sr) == nil && sr.Reason != "" {
			return "lucy", "a stop was requested: " + sr.Reason, true
		}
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
