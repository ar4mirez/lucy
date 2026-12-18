package server

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/runner"
)

// The oracle is LUCY-VIEW-001 and D5: a viewer shows a run's live session as it streams, in any
// terminal, and never owns or touches it; what the run streams is untrusted and shown as recorded.

// askingExec streams a line and a question, then waits on the answer.
type askingExec struct{ polls int }

func (x *askingExec) Poll() runner.Update {
	x.polls++
	if x.polls == 1 {
		return runner.Update{Events: []runner.Event{{Kind: runner.KindOutput, Text: "reading the repo"},
			{Kind: runner.KindAsking, Text: "which account?\x1b[2K", Question: "q1"}}}
	}
	return runner.Update{}
}
func (x *askingExec) Stop() {}

type askingExecutor struct{}

func (askingExecutor) Start(context.Context, runner.Lease) (runner.Execution, error) {
	return &askingExec{}, nil
}

func attachRead(t *testing.T, f *fixture, p api.AttachParams) api.AttachPage {
	t.Helper()
	var page api.AttachPage
	if err := f.client.Call(ctx, api.MethodAttach, p, &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func TestAttachFollowsARunsSession(t *testing.T) {
	f := start(t, os.Geteuid(), 0, withBroker)
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f1#1", Org: "acme", Project: "web", Flight: "f1", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	// Queued, nothing streamed yet: a read waits out wait_ms and answers with no event.
	began := time.Now()
	page := attachRead(t, f, api.AttachParams{Run: "acme/f1#1", WaitMS: 300})
	if page.State != "queued" || page.Final || page.Asking || page.Flight != "f1" || len(page.Events) != 0 || time.Since(began) < 250*time.Millisecond {
		t.Fatalf("queued %+v after %v", page, time.Since(began))
	}
	// A waiting read is answered as soon as the run streams.
	waiting := make(chan api.AttachPage, 1)
	go func() {
		var p api.AttachPage
		_ = f.client.Call(ctx, api.MethodAttach, api.AttachParams{Run: "acme/f1#1", AfterSeq: page.Next, WaitMS: 15000}, &p)
		waiting <- p
	}()
	time.Sleep(100 * time.Millisecond)
	r, err := runner.New(runner.Config{ID: "local", Org: "acme", Protocol: runner.Remote{Client: f.client}, Executor: oneShotExecutor{},
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	streamed := time.Now()
	for range 3 {
		if err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case p := <-waiting:
		if len(p.Events) == 0 || time.Since(streamed) > 5*time.Second {
			t.Fatalf("the waiting read %+v", p)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting read was not answered when the run streamed")
	}
	// From the start: what the run streamed, then lucy's word on how it ended; the run is final.
	page = attachRead(t, f, api.AttachParams{Run: "acme/f1#1"})
	var shown []string
	for _, e := range page.Events {
		shown = append(shown, e.Kind+": "+e.Text)
	}
	if !page.Final || page.State != "done" || strings.Join(shown, " | ") != "output: one | output: two | lucy: the run finished: done" {
		t.Fatalf("the run's session %+v: %v", page, shown)
	}
	// Reading on from the end returns at once with nothing more, the run being over.
	if p := attachRead(t, f, api.AttachParams{Run: "acme/f1#1", AfterSeq: page.Next, WaitMS: 15000}); len(p.Events) != 0 || !p.Final {
		t.Fatalf("after the end %+v", p)
	}
	// Reads are queries: none is recorded as a command, and the run is as it was.
	evs, err := f.store.ReadStream(ctx, CommandStream, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if strings.Contains(string(e.Payload), api.MethodAttach) {
			t.Fatalf("attach.read was recorded: %s", e.Payload)
		}
	}
	// Another org's name for the run, or a run that does not exist, is no such run.
	for _, run := range []string{"beta/f1#1", "acme/f9#1", "f1#1"} {
		err := f.client.Call(ctx, api.MethodAttach, api.AttachParams{Run: run}, &api.AttachPage{})
		wantCode(t, err, api.CodeInvalidParams)
	}
}

func TestAttachShowsAnOpenQuestion(t *testing.T) {
	f := start(t, os.Geteuid(), 0, withBroker)
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f2#1", Org: "acme", Project: "web", Flight: "f2", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	r, err := runner.New(runner.Config{ID: "local", Org: "acme", Protocol: runner.Remote{Client: f.client}, Executor: askingExecutor{},
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	page := attachRead(t, f, api.AttachParams{Run: "acme/f2#1"})
	if page.State != "leased" || page.Final || !page.Asking || page.Question != "which account?\x1b[2K" || len(page.Events) != 2 ||
		page.Events[1].Kind != "asking" {
		t.Fatalf("an asking run %+v", page)
	}
}

// chattyExec streams more lines in one beat than one attach.read returns, then finishes.
type chattyExec struct{ polls int }

func (x *chattyExec) Poll() runner.Update {
	x.polls++
	if x.polls == 1 {
		evs := make([]runner.Event, attachLimit+20)
		for i := range evs {
			evs[i] = runner.Event{Kind: runner.KindOutput, Text: "line"}
		}
		return runner.Update{Events: evs}
	}
	return runner.Update{Result: &runner.Result{Outcome: runner.OutcomeDone}}
}
func (x *chattyExec) Stop() {}

type chattyExecutor struct{}

func (chattyExecutor) Start(context.Context, runner.Lease) (runner.Execution, error) {
	return &chattyExec{}, nil
}

func TestAttachEndsOnlyAtTheEndOfAFinishedRunsStream(t *testing.T) {
	f := start(t, os.Geteuid(), 0, withBroker)
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f3#1", Org: "acme", Project: "web", Flight: "f3", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	r, err := runner.New(runner.Config{ID: "local", Org: "acme", Protocol: runner.Remote{Client: f.client}, Executor: chattyExecutor{},
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// The run is over, but a full page is not the end of its stream.
	page := attachRead(t, f, api.AttachParams{Run: "acme/f3#1"})
	if page.Final || page.Reason != "" || page.State != "done" {
		t.Fatalf("a full page of a finished run %+v", page)
	}
	shown := len(page.Events)
	var last api.AttachEvent
	for !page.Final {
		page = attachRead(t, f, api.AttachParams{Run: "acme/f3#1", AfterSeq: page.Next, WaitMS: 15000})
		shown += len(page.Events)
		if len(page.Events) > 0 {
			last = page.Events[len(page.Events)-1]
		}
	}
	if shown != attachLimit+21 || last.Kind != "lucy" || last.Text != "the run finished: done" {
		t.Fatalf("%d events shown, the last %+v", shown, last)
	}
}

// A read on a quiet run waits within the call's own deadline and answers with the page: a wait_ms
// longer than the daemon's call timeout never turns a quiet stretch into a timeout error.
func TestAttachWaitEndsWithinTheCallDeadline(t *testing.T) {
	f := start(t, os.Geteuid(), 0, func(o *Options) { withBroker(o); o.CallTimeout = 1500 * time.Millisecond })
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f4#1", Org: "acme", Project: "web", Flight: "f4", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	page := attachRead(t, f, api.AttachParams{Run: "acme/f4#1", WaitMS: 5000})
	if page.State != "queued" || page.Final || len(page.Events) != 0 || time.Since(began) < 500*time.Millisecond {
		t.Fatalf("a quiet run %+v after %v", page, time.Since(began))
	}
}

// A viewer that dies mid-read, as a herdr pane or a terminal that crashes or is killed, is only a
// viewer gone (LUCY-VIEW-003, D5): the run's session keeps streaming and ends on its own, and the
// next viewer sees everything it streamed meanwhile.
func TestAViewerThatDiesLeavesTheSessionRunning(t *testing.T) {
	f := start(t, os.Geteuid(), 0, withBroker)
	if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: "f3#1", Org: "acme", Project: "web", Flight: "f3", Generation: 1, Goal: "g"}); err != nil {
		t.Fatal(err)
	}
	// The viewer waits on the run, then dies: its request is cut off mid-wait.
	vctx, die := context.WithCancel(ctx)
	gone := make(chan error, 1)
	go func() {
		gone <- f.client.Call(vctx, api.MethodAttach, api.AttachParams{Run: "acme/f3#1", WaitMS: 15000}, &api.AttachPage{})
	}()
	time.Sleep(100 * time.Millisecond)
	die()
	if err := <-gone; err == nil {
		t.Fatal("the dead viewer's read returned no error")
	}
	// The session goes on without it: the runner leases, streams and finishes the run.
	r, err := runner.New(runner.Config{ID: "local", Org: "acme", Protocol: runner.Remote{Client: f.client}, Executor: oneShotExecutor{},
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// A new viewer attaches and sees all of it, and the run's own end.
	page := attachRead(t, f, api.AttachParams{Run: "acme/f3#1"})
	var shown []string
	for _, e := range page.Events {
		shown = append(shown, e.Kind+": "+e.Text)
	}
	if !page.Final || page.State != "done" || strings.Join(shown, " | ") != "output: one | output: two | lucy: the run finished: done" {
		t.Fatalf("after the viewer died %+v: %v", page, shown)
	}
}

// A flight named alone stands for its live run, or its latest when none is live; <flight>@<n> names
// run n with no # to quote; a run that does not exist is refused with the flight's runs and what
// its next run waits on (#229).
func TestAttachByFlightAndNoSuchRun(t *testing.T) {
	flights := []api.FlightInfo{{Org: "acme", Name: "f1", State: "asking"}}
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		withBroker(o)
		o.Flights = func() []api.FlightInfo { return flights }
	})
	submit := func(gen int) {
		t.Helper()
		id := "f1#" + string(rune('0'+gen))
		if err := f.srv.opts.Runs.Submit(ctx, runner.Task{Run: id, Org: "acme", Project: "web", Flight: "f1", Generation: gen, Goal: "g"}); err != nil {
			t.Fatal(err)
		}
	}
	runs := func(name string) string { return attachRead(t, f, api.AttachParams{Run: name}).Run }
	help := func(name string) string {
		t.Helper()
		ae := wantCode(t, f.client.Call(ctx, api.MethodAttach, api.AttachParams{Run: name}, &api.AttachPage{}), api.CodeInvalidParams)
		return ae.Data.Help
	}

	// No run yet: the flight is named, and the next run waits on the owner's answer.
	if h := help("acme/f1"); !strings.Contains(h, "no such run acme/f1") || !strings.Contains(h, "has no run yet") || !strings.Contains(h, "`lucy questions`") {
		t.Errorf("a flight with no run: %q", h)
	}
	if h := help("acme/nope"); !strings.Contains(h, "no Flight of that name has a run") || !strings.Contains(h, "lucy flights") {
		t.Errorf("a name no flight has: %q", h)
	}

	submit(1)
	if got := runs("acme/f1"); got != "acme/f1#1" {
		t.Errorf("the flight's only run: %q", got)
	}
	if got := runs("acme/f1@1"); got != "acme/f1#1" {
		t.Errorf("a run with @: %q", got)
	}
	r, err := runner.New(runner.Config{ID: "local", Org: "acme", Protocol: runner.Remote{Client: f.client}, Executor: oneShotExecutor{},
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	submit(2)
	// Run 1 is over and run 2 is live: the flight stands for the live one; run 1 stays nameable.
	if got := runs("acme/f1"); got != "acme/f1#2" {
		t.Errorf("the live run: %q", got)
	}
	if got := runs("acme/f1#1"); got != "acme/f1#1" {
		t.Errorf("run 1: %q", got)
	}
	// Once run 2 is over too, no run is live and the flight stands for its latest.
	for range 3 {
		if err := r.Step(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if p := attachRead(t, f, api.AttachParams{Run: "acme/f1"}); p.Run != "acme/f1#2" || p.State != "done" {
		t.Errorf("the latest run: %+v", p)
	}
	h := help("acme/f1#9")
	for _, want := range []string{"no such run acme/f1#9", "acme/f1#1 (done)", "acme/f1#2 (done)", "run 3 starts once its Pilot's question is answered"} {
		if !strings.Contains(h, want) {
			t.Errorf("the refusal %q lacks %q", h, want)
		}
	}
	// The flight ended: no further run starts, and the latest run is the one a bare flight names.
	flights[0].State = "grounded"
	if h := help("acme/f1@9"); !strings.Contains(h, "the Flight is grounded: no further run starts") {
		t.Errorf("a finished flight: %q", h)
	}
	// Another org's flight is none of this org's.
	if h := help("beta/f1"); !strings.Contains(h, "no such run beta/f1") {
		t.Errorf("another org: %q", h)
	}
}
