// Package telemetry is lucy's OpenTelemetry traces (LUCY-OPS-004): spans built from the event log
// and written as OTLP/JSON, with the standard library only. A span is made when what it covers
// ends (a flight lands, reports or grounds, a Pilot session exits, a run finishes, a check stage ran, a
// review completed), from that event and the start its stream already recorded, so the traces need
// no state of their own and a restart loses none.
//
// A span carries ids, names, timings, states and counts only: never a goal, a prompt, a question,
// an answer, code, a finding's text or a reason a Pilot wrote, and never a secret.
package telemetry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/check"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Span is one finished span.
type Span struct {
	TraceID, SpanID, ParentID string // lowercase hex: 32, 16 and 16 (or empty) digits
	Name                      string
	Start, End                time.Time
	Attrs                     map[string]any // string, int64 or bool values only
	Failed                    bool
}

func id(n int, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:n])
}

// flightTrace is a flight's trace id; flightSpan its root span's id.
func flightTrace(org, flight string) string { return id(16, "trace", org, flight) }
func flightSpan(org, flight string) string  { return id(8, "flight", org, flight) }
func runSpan(org, run string) string        { return id(8, "run", org, run) }

// flightOf is the flight of run "<flight>#<generation>".
func flightOf(run string) string {
	f, _, _ := strings.Cut(run, "#")
	return f
}

// Reader is what spans read: the stream an ending event belongs to.
type Reader interface {
	ReadStream(ctx context.Context, stream string, afterVersion int64, limit int) ([]eventstore.Event, error)
}

// FromEvent returns the spans event e ends, reading its stream for the start: none for an event
// that ends nothing.
func FromEvent(ctx context.Context, r Reader, e eventstore.Event) ([]Span, error) {
	switch {
	case strings.HasPrefix(e.Stream, "task/") && isFlightEnd(e.Type):
		return flightEnd(ctx, r, e)
	case strings.HasPrefix(e.Stream, "task/") && e.Type == (tower.PilotExited{}).EventType():
		return sessionEnd(ctx, r, e)
	case strings.HasPrefix(e.Stream, runner.StreamPrefix) && e.Type == (runner.Leased{}).EventType():
		return pilotSetting(ctx, r, e)
	case strings.HasPrefix(e.Stream, runner.StreamPrefix) && e.Type == (runner.Finished{}).EventType():
		return runEnd(ctx, r, e)
	case strings.HasPrefix(e.Stream, check.StreamPrefix) && e.Type == (check.Ran{}).EventType():
		return stage(e)
	case strings.HasPrefix(e.Stream, review.StreamPrefix) && e.Type == (review.Completed{}).EventType():
		return reviewed(e)
	}
	return nil, nil
}

func isFlightEnd(t string) bool {
	return t == (tower.Takeoff{}).EventType() || t == (tower.Grounded{}).EventType() || t == (tower.MergedOutside{}).EventType() ||
		t == (tower.Reported{}).EventType()
}

// orgFlight splits a task stream, task/<org>/<flight>.
func orgFlight(stream string) (string, string) {
	rest := strings.TrimPrefix(stream, "task/")
	org, flight, _ := strings.Cut(rest, "/")
	return org, flight
}

func first(ctx context.Context, r Reader, stream string) (eventstore.Event, bool, error) {
	evs, err := r.ReadStream(ctx, stream, 0, 1)
	if err != nil || len(evs) == 0 {
		return eventstore.Event{}, false, err
	}
	return evs[0], true, nil
}

func flightEnd(ctx context.Context, r Reader, e eventstore.Event) ([]Span, error) {
	org, flight := orgFlight(e.Stream)
	start, ok, err := first(ctx, r, e.Stream)
	if err != nil || !ok {
		return nil, err
	}
	s := Span{TraceID: flightTrace(org, flight), SpanID: flightSpan(org, flight), Name: "flight", Start: start.Time, End: e.Time,
		Attrs: map[string]any{"lucy.org": org, "lucy.flight": flight, "lucy.outcome": strings.TrimPrefix(e.Type, "task.")}}
	if e.Type == (tower.Grounded{}).EventType() {
		var g tower.Grounded
		if json.Unmarshal(e.Payload, &g) == nil {
			s.Attrs["lucy.reason"] = g.Reason // one of the Tower's fixed reasons, never its detail
		}
		s.Failed = true
	}
	return []Span{s}, nil
}

func sessionEnd(ctx context.Context, r Reader, e eventstore.Event) ([]Span, error) {
	var x tower.PilotExited
	if err := json.Unmarshal(e.Payload, &x); err != nil {
		return nil, nil
	}
	org, flight := orgFlight(e.Stream)
	evs, err := r.ReadStream(ctx, e.Stream, 0, int(e.StreamVersion))
	if err != nil {
		return nil, err
	}
	start := e.Time
	for _, s := range evs {
		var p tower.PilotStarted
		if s.Type == (tower.PilotStarted{}).EventType() && json.Unmarshal(s.Payload, &p) == nil && p.Session == x.Session {
			start = s.Time
		}
	}
	return []Span{{TraceID: flightTrace(org, flight), SpanID: id(8, "session", org, flight, x.Session), ParentID: flightSpan(org, flight),
		Name: "pilot session", Start: start, End: e.Time, Failed: x.Exit != tower.ExitDone,
		Attrs: map[string]any{"lucy.org": org, "lucy.flight": flight, "lucy.session": x.Session, "lucy.generation": int64(x.Generation),
			"lucy.exit": x.Exit}}}, nil
}

func runEnd(ctx context.Context, r Reader, e eventstore.Event) ([]Span, error) {
	var fin runner.Finished
	if err := json.Unmarshal(e.Payload, &fin); err != nil {
		return nil, nil
	}
	start, ok, err := first(ctx, r, e.Stream)
	if err != nil || !ok {
		return nil, err
	}
	var q runner.Queued
	if json.Unmarshal(start.Payload, &q) != nil || q.Org == "" {
		return nil, nil
	}
	run := strings.TrimPrefix(e.Stream, runner.StreamPrefix+q.Org+"/")
	return []Span{{TraceID: flightTrace(q.Org, q.Flight), SpanID: runSpan(q.Org, run), ParentID: flightSpan(q.Org, q.Flight),
		Name: "run", Start: start.Time, End: e.Time, Failed: fin.Outcome != runner.OutcomeDone,
		Attrs: map[string]any{"lucy.org": q.Org, "lucy.flight": q.Flight, "lucy.run": run, "lucy.generation": int64(q.Generation),
			"lucy.outcome": string(fin.Outcome), "lucy.pushed": fin.Pushed}}}, nil
}

func stage(e eventstore.Event) ([]Span, error) {
	var x check.Ran
	if err := json.Unmarshal(e.Payload, &x); err != nil {
		return nil, nil
	}
	org := strings.TrimPrefix(e.Stream, check.StreamPrefix)
	return []Span{{TraceID: id(16, "check", org, x.Tree), SpanID: id(8, "stage", org, e.Stream, x.Stage, x.Key, e.Time.String()),
		Name: "check " + x.Stage, Start: e.Time.Add(-x.Duration), End: e.Time, Failed: x.Failed(),
		Attrs: map[string]any{"lucy.org": org, "lucy.runway": x.Runway, "lucy.stage": x.Stage, "lucy.enforcement": x.Enforcement,
			"lucy.outcome": x.Outcome}}}, nil
}

func reviewed(e eventstore.Event) ([]Span, error) {
	var c review.Completed
	if err := json.Unmarshal(e.Payload, &c); err != nil {
		return nil, nil
	}
	org := strings.TrimPrefix(e.Stream, review.StreamPrefix)
	flight := flightOf(c.Run)
	attrs := map[string]any{"lucy.org": org, "lucy.run": c.Run, "lucy.blockers": int64(c.Blockers), "lucy.tokens": c.Tokens,
		"lucy.same_family": c.SameFamily, "lucy.security": c.Security}
	if c.Failure != "" {
		attrs["lucy.failure"] = c.Failure // one of the review's fixed kinds, never its error text
	}
	return []Span{{TraceID: flightTrace(org, flight), SpanID: id(8, "review", org, c.Run, c.Commit, e.Time.String()), ParentID: runSpan(org, c.Run),
		Name: "review", Start: e.Time, End: e.Time, Failed: !c.Passed(), Attrs: attrs}}, nil
}

// pilotSetting belongs to the run trace even if the run later expires or is replaced.
func pilotSetting(ctx context.Context, r Reader, e eventstore.Event) ([]Span, error) {
	var lease runner.Leased
	if json.Unmarshal(e.Payload, &lease) != nil || lease.Policy.Routing.Reason == "" {
		return nil, nil
	}
	start, ok, err := first(ctx, r, e.Stream)
	if err != nil || !ok {
		return nil, err
	}
	var q runner.Queued
	if json.Unmarshal(start.Payload, &q) != nil || q.Org == "" {
		return nil, nil
	}
	d := lease.Policy.Routing
	run := strings.TrimPrefix(e.Stream, runner.StreamPrefix+q.Org+"/")
	return []Span{{TraceID: flightTrace(q.Org, q.Flight), SpanID: id(8, e.Stream, "pilot_setting"), ParentID: runSpan(q.Org, run),
		Name: "Pilot setting", Start: e.Time, End: e.Time,
		Attrs: map[string]any{"lucy.org": q.Org, "lucy.flight": q.Flight, "lucy.run": run, "lucy.class": d.Class,
			"lucy.harness": d.Setting.Harness, "lucy.harness_version": d.Setting.Version, "lucy.model": d.Setting.Model,
			"lucy.effort": d.Setting.Effort, "lucy.routing_reason": d.Reason}}}, nil
}
