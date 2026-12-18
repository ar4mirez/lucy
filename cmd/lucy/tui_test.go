package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

// The oracle is LUCY-VIEW-002 and D5: the TUI shows orgs, flights, runs, decisions and events,
// hands off to lucy attach, never owns a session, and refreshes by reading only; it writes only on the
// owner's y: the cancel key's call, an approval or an answer (issue 258); what runs wrote is escaped.

func tuiSnap() tuiSnapshot {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return tuiSnapshot{at: at, status: api.Status{ServerVersion: "1.2.3", EventHead: 9},
		flights: api.FlightList{Flights: []api.FlightInfo{{Org: "acme", Name: "f1", State: "flying", Goal: "fix\x1b]0;owned\x07 it"}}},
		runs: []api.RunInfo{
			{Run: "f1#1", Org: "acme", Flight: "f1", State: "done", Position: 1, Activity: at},
			{Run: "f1#2", Org: "acme", Flight: "f1", State: "leased", Asking: true, Placement: "host", Position: 2, Activity: at},
		},
		live:      map[string]int{"acme": 1},
		decisions: api.CatalogList{Decisions: []api.CatalogDecision{{ID: "DEC-7", Scope: "acme/f1", Summary: "merge holds\x1b[2K"}}},
		events:    api.EventsPage{Events: []api.EventInfo{{Seq: 9, Type: "run.event", Stream: "run/acme/f1#2", Actor: "runner/local", Time: at}}},
	}
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

// screen is the dashboard as it reads, without colours.
func screen(m *tuiModel) string { return ansi.Strip(m.render()) }

func TestTUIShowsEachViewEscaped(t *testing.T) {
	m := newTUI(nil, nil)
	m.Update(tuiSnap())
	out := m.render()
	if !strings.Contains(out, "acme: 1 flights, 1 live runs") || !strings.Contains(ansi.Strip(out), "1 need you") {
		t.Fatalf("the orgs line:\n%s", out)
	}
	if !strings.Contains(out, `fix\u001B]0;owned\u0007 it`) || strings.Contains(out, "]0;owned\x07") {
		t.Fatalf("a flight's goal is not escaped:\n%q", out)
	}
	m.Update(key("3"))
	if out := m.render(); !strings.Contains(out, `merge holds\u001B[2K`) || strings.Contains(out, "holds\x1b[2K") {
		t.Fatalf("decisions:\n%q", out)
	}
	m.Update(key("tab"))
	if out := m.render(); !strings.Contains(out, "run/acme/f1#2") {
		t.Fatalf("events:\n%q", out)
	}
	m.Update(key("tab")) // back round to flights
	if tuiTabs[m.tab] != "flights" {
		t.Fatalf("tab %d", m.tab)
	}
}

func TestTUIHandsOffToAttachViewOnly(t *testing.T) {
	var asked []string
	m := newTUI(nil, func(run string) *exec.Cmd {
		asked = append(asked, run)
		return exec.Command("true")
	})
	m.Update(tuiSnap())
	// Enter on the flights view attaches to nothing.
	if _, cmd := m.Update(key("enter")); cmd != nil || len(asked) != 0 {
		t.Fatalf("enter on flights: %v %v", cmd, asked)
	}
	// The runs view lists the newest run first, the live one: enter attaches to it.
	m.Update(key("2"))
	if out := screen(m); !strings.Contains(out, "leased, asking") || !strings.Contains(out, "enter attach (view-only)") {
		t.Fatalf("runs:\n%s", out)
	}
	if _, cmd := m.Update(key("enter")); cmd == nil {
		t.Fatal("enter on a run did not hand off")
	}
	if !slices.Equal(asked, []string{"acme/f1#2"}) {
		t.Fatalf("attached to %v", asked)
	}
	// Coming back says the session keeps running.
	m.Update(tuiAttached{})
	if !strings.Contains(screen(m), "detached; the session keeps running") {
		t.Fatalf("after attach:\n%s", screen(m))
	}
	if _, cmd := m.Update(key("q")); cmd == nil {
		t.Fatal("q does not quit")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("q does not quit")
	}
}

// The attach the TUI hands off to is this lucy's attach on the run, on the same socket, view-only.
func TestTUIAttachCommandIsViewOnly(t *testing.T) {
	cmd := tuiAttachCmd("/opt/lucy", "/run/lucy.sock", "", "acme/f1#2")
	if !slices.Equal(cmd.Args, []string{"/opt/lucy", "attach", "--quit-keys", "--socket", "/run/lucy.sock", "acme/f1#2"}) || slices.Contains(cmd.Args, "--input") {
		t.Fatalf("attach command %v", cmd.Args)
	}
	cmd = tuiAttachCmd("/opt/lucy", "https://127.0.0.1:7443", "home", "acme/f1#2")
	if !slices.Equal(cmd.Args, []string{"/opt/lucy", "--remote", "home", "attach", "--quit-keys", "acme/f1#2"}) {
		t.Fatalf("attach command through a remote %v", cmd.Args)
	}
}

// One refresh loop runs whatever the user does: r and coming back from attach start a new
// generation, and an older generation's snapshot or tick starts nothing.
func TestTUIKeepsOneRefreshLoop(t *testing.T) {
	m := newTUI(nil, func(string) *exec.Cmd { return exec.Command("true") })
	if m.Init() == nil {
		t.Fatal("Init does not load")
	}
	for range 3 {
		if _, cmd := m.Update(key("r")); cmd == nil {
			t.Fatal("r does not load")
		}
	}
	m.Update(tuiAttached{})
	last := m.gen
	pending := 0
	for gen := 1; gen <= last; gen++ {
		s := tuiSnap()
		s.gen = gen
		if _, cmd := m.Update(s); cmd != nil {
			pending++
		}
	}
	if pending != 1 {
		t.Fatalf("%d tick chains live after %d loads", pending, last)
	}
	for gen := 1; gen < last; gen++ {
		if _, cmd := m.Update(tuiTick{gen}); cmd != nil || m.gen != last {
			t.Fatalf("a tick of generation %d started a load", gen)
		}
	}
	if _, cmd := m.Update(tuiTick{last}); cmd == nil || m.gen != last+1 {
		t.Fatal("the newest tick does not load")
	}
}

// Enter on a finished run shows what it stored instead of handing off to an attach that would end
// at once; it is read once, nothing refreshes while it is open, and q and Esc go back to the runs.
func TestTUIShowsAFinishedRunsStoredOutput(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	log := "stage test failed:\n\tgot \x1b[2K7\n" + strings.Repeat("line\n", 40) + "the last line"
	payload, err := json.Marshal(map[string]string{"kind": "output", "text": log})
	if err != nil {
		t.Fatal(err)
	}
	d := &tuiDaemon{events: []api.EventInfo{
		{Seq: 3, Type: "run.event", Actor: "runner/local", Time: at, Payload: payload},
		{Seq: 4, Type: "run.finished", Actor: "runner/local", Time: at, Payload: json.RawMessage(`{"outcome":"failed","reason":"the check failed"}`)},
	}}
	m := newTUI(tuiClient(t, d), func(string) *exec.Cmd {
		t.Fatal("a finished run was handed off to attach")
		return nil
	})
	for _, back := range []string{"q", "esc"} {
		snap := tuiSnap()
		snap.gen = m.gen
		m.Update(snap)
		m.Update(key("2"))
		m.Update(key("j")) // the older run, done
		if out := screen(m); !strings.Contains(out, "enter view") {
			t.Fatalf("runs:\n%s", out)
		}
		_, load := m.Update(key("enter"))
		if load == nil {
			t.Fatal("enter did not open the run")
		}
		if _, cmd := m.Update(load()); cmd != nil {
			t.Fatal("reading a finished run scheduled more work")
		}
		out := ansi.Strip(m.View().Content)
		for _, want := range []string{"acme/f1#1  ✓ done", "[output]", "stage test failed:", `    got \u001B[2K7`} {
			if !strings.Contains(out, want) {
				t.Fatalf("no %q in:\n%s", want, out)
			}
		}
		// A tick or snapshot from before the view opened starts nothing, so it stays still.
		if _, cmd := m.Update(tuiTick{snap.gen}); cmd != nil {
			t.Fatal("the refresh loop runs under the detail view")
		}
		if _, cmd := m.Update(snap); cmd != nil || ansi.Strip(m.View().Content) != out {
			t.Fatal("a late snapshot changed the detail view")
		}
		m.Update(key("G"))
		if out := ansi.Strip(m.View().Content); !strings.Contains(out, "the last line") || !strings.Contains(out, "failed: the check failed") {
			t.Fatalf("the end:\n%s", out)
		}
		m.Update(key("g"))
		if got := ansi.Strip(m.View().Content); got != out {
			t.Fatalf("g does not return to the top:\n%s", got)
		}
		_, cmd := m.Update(key(back))
		if cmd == nil || m.detail != nil {
			t.Fatalf("%s does not go back", back)
		}
		if _, ok := cmd().(tuiSnapshot); !ok || tuiTabs[m.tab] != "runs" || !strings.Contains(ansi.Strip(m.View().Content), "enter view") {
			t.Fatalf("%s: not back on the runs, refreshing:\n%s", back, m.View().Content)
		}
	}
}

// Every live run is counted and kept, even one older than the newest runs kept.
func TestTUIKeepsEveryLiveRun(t *testing.T) {
	d := &tuiDaemon{}
	for i := 1; i <= tuiMaxRuns+50; i++ {
		state := "done"
		if i <= 2 || i == tuiMaxRuns+50 {
			state = "queued"
		}
		d.runs = append(d.runs, api.RunInfo{Run: fmt.Sprintf("f1#%d", i), Org: "acme", State: state, Position: int64(i)})
	}
	s := readSnapshot(context.Background(), tuiClient(t, d))
	if s.err != nil {
		t.Fatal(s.err)
	}
	if len(s.runs) != tuiMaxRuns+2 || s.runs[0].Run != "f1#1" || s.runs[1].Run != "f1#2" || s.runs[2].Run != "f1#51" {
		t.Fatalf("kept %d runs, first %v", len(s.runs), s.runs[:3])
	}
	if s.live["acme"] != 3 {
		t.Fatalf("live %v", s.live)
	}
	m := newTUI(nil, nil)
	m.Update(s)
	if out := screen(m); !strings.Contains(out, "acme: 0 flights, 3 live runs") {
		t.Fatalf("the orgs line:\n%s", out)
	}
}

// Live runs older than the newest are paged until none is left.
func TestTUIPagesOlderLiveRuns(t *testing.T) {
	d := &tuiDaemon{}
	for i := 1; i <= 700+tuiMaxRuns; i++ {
		state := "done"
		if i <= 600 {
			state = "queued"
		}
		d.runs = append(d.runs, api.RunInfo{Run: fmt.Sprintf("f1#%d", i), Org: "acme", State: state, Position: int64(i)})
	}
	s := readSnapshot(context.Background(), tuiClient(t, d))
	if s.err != nil {
		t.Fatal(s.err)
	}
	if len(s.runs) != 600+tuiMaxRuns || s.runs[599].Position != 600 || s.runs[600].Position != 701 || s.live["acme"] != 600 {
		t.Fatalf("kept %d runs, live %v", len(s.runs), s.live)
	}
}

// However long the history, a refresh reads it in two runs.list calls and keeps the newest runs.
func TestTUIRefreshIsBoundedByHistory(t *testing.T) {
	d := &tuiDaemon{}
	for i := 1; i <= 5000; i++ {
		d.runs = append(d.runs, api.RunInfo{Run: fmt.Sprintf("f1#%d", i), Org: "acme", State: "done", Position: int64(i)})
	}
	s := readSnapshot(context.Background(), tuiClient(t, d))
	if s.err != nil {
		t.Fatal(s.err)
	}
	if !reflect.DeepEqual(s.runs, d.runs[len(d.runs)-tuiMaxRuns:]) {
		t.Fatalf("kept %d runs, not the last %d", len(s.runs), tuiMaxRuns)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Equal(d.returned, []int{tuiMaxRuns, 0}) {
		t.Fatalf("runs.list answered %v runs", d.returned)
	}
}

// A refresh reads only: status, flights, runs, decisions and events.
func TestTUIRefreshOnlyReads(t *testing.T) {
	d := &tuiDaemon{}
	s := readSnapshot(context.Background(), tuiClient(t, d))
	if s.err != nil {
		t.Fatal(s.err)
	}
	d.mu.Lock()
	calls := slices.Clone(d.calls)
	d.mu.Unlock()
	want := []string{api.MethodStatus, api.MethodFlights, api.MethodRuns, api.MethodRuns, api.MethodDecList, api.MethodEvents}
	if !slices.Equal(calls, want) {
		t.Fatalf("a refresh called %v", calls)
	}
}

// tuiClient serves d on a fresh socket and dials it.
func tuiClient(t *testing.T, d *tuiDaemon) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: d, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c := client.New(sock, "lucy-tui-test", "test")
	t.Cleanup(func() { c.Close() })
	return c
}

// runsPage answers runs.list over d.runs, which are in queued order, as the daemon does.
func (d *tuiDaemon) runsPage(p api.RunsParams) api.RunsPage {
	var rs []api.RunInfo
	for _, r := range d.runs {
		if r.Position > p.After && (!p.Live || tuiLive(r)) {
			rs = append(rs, r)
		}
	}
	limit := p.Limit
	if limit == 0 {
		limit = api.DefaultEventsLimit
	}
	page := api.RunsPage{Runs: rs, Next: p.After}
	if len(rs) > limit {
		if p.Latest {
			page.Runs = rs[len(rs)-limit:]
		} else {
			page.Runs, page.More = rs[:limit], true
		}
	}
	if n := len(page.Runs); n > 0 {
		page.Next = page.Runs[n-1].Position
	}
	return page
}

// tuiDaemon answers the TUI's reads with its runs, as runs.list pages them, and otherwise with empty
// results, and records the methods called.
type tuiDaemon struct {
	mu        sync.Mutex
	calls     []string
	runs      []api.RunInfo
	returned  []int              // how many runs each runs.list answered
	events    []api.EventInfo    // answered one per page to events.list of a run
	cancels   []api.CancelParams // the flights.cancel calls
	cancelErr *api.Error         // when set, the answer to flights.cancel
	sent      []string           // each approval or answer: the method and its params
	refuse    string             // when set, approvals and answers are refused with it
	attaches  []api.AttachParams // the attach.read calls
	attach    api.AttachPage     // the answer to attach.read
	// refuseAttach, when set, is what attach.read is refused with.
	refuseAttach string
}

func (d *tuiDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     json.RawMessage  `json:"id"`
		Method string           `json:"method"`
		Raw    json.RawMessage  `json:"params"`
		Params api.EventsParams `json:"-"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	_ = json.Unmarshal(req.Raw, &req.Params)
	d.mu.Lock()
	d.calls = append(d.calls, req.Method)
	if req.Method == api.MethodCancel {
		var p api.CancelParams
		_ = json.Unmarshal(req.Raw, &p)
		d.cancels = append(d.cancels, p)
		if d.cancelErr != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": d.cancelErr})
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()
		res := api.CancelResult{Org: p.Org, Flight: p.Flight, State: "grounded", Reason: "cancelled", By: "owner", Stopped: true, Run: p.Org + "/" + p.Flight + "#2"}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
		return
	}
	if req.Method == api.MethodApprove || req.Method == api.MethodAnswer {
		d.sent = append(d.sent, req.Method+" "+string(req.Raw))
	}
	if req.Method == api.MethodAttach {
		var p api.AttachParams
		_ = json.Unmarshal(req.Raw, &p)
		d.attaches = append(d.attaches, p)
	}
	d.mu.Unlock()
	if req.Method == api.MethodAttach && d.refuseAttach != "" {
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": api.NewError(api.CodeInvalidParams, d.refuseAttach)})
		return
	}
	results := map[string]any{api.MethodStatus: api.Status{EventHead: 3}, api.MethodFlights: api.FlightList{},
		api.MethodDecList: api.CatalogList{}, api.MethodEvents: api.EventsPage{}, api.MethodAttach: d.attach,
		api.MethodApprove: api.ApproveResult{Flight: "f1", State: "review"}, api.MethodAnswer: api.AnswerResult{Flight: "f1", State: "flying"}}
	if d.refuse != "" && (req.Method == api.MethodApprove || req.Method == api.MethodAnswer) {
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": api.NewError(api.CodeInvalidParams, d.refuse)})
		return
	}
	if req.Method == api.MethodRuns {
		var p api.RunsParams
		_ = json.Unmarshal(req.Raw, &p)
		page := d.runsPage(p)
		d.returned = append(d.returned, len(page.Runs))
		results[api.MethodRuns] = page
	}
	if req.Method == api.MethodEvents && req.Params.Run != "" {
		page := api.EventsPage{Events: []api.EventInfo{}}
		for i, e := range d.events {
			if e.Seq > req.Params.AfterSeq {
				page = api.EventsPage{Events: []api.EventInfo{e}, Next: e.Seq, More: i < len(d.events)-1}
				break
			}
		}
		results[api.MethodEvents] = page
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": results[req.Method]})
}

// The header names this binary's version beside the daemon's, and warns when they differ: a
// dashboard left open across an upgrade is an older program than the daemon it reads (D1). The
// tab bar's digits are hotkeys, bracketed, and what each tab holds is a count after its name (D2).
func TestTUIHeaderShowsBothVersionsAndTheTabKeys(t *testing.T) {
	m := newTUI(tuiClient(t, &tuiDaemon{}), func(string) *exec.Cmd { return nil })
	snap := tuiSnap()
	snap.gen = m.gen
	m.Update(snap)
	m.version = snap.status.ServerVersion
	same := screen(m)
	if !strings.Contains(same, "lucy tui "+snap.status.ServerVersion+" (daemon "+snap.status.ServerVersion+")") || strings.Contains(same, "version mismatch") {
		t.Fatalf("matching versions:\n%s", same)
	}
	m.version = "0.24.3"
	old := screen(m)
	for _, want := range []string{"lucy tui 0.24.3 (daemon " + snap.status.ServerVersion + ")", "version mismatch: this is 0.24.3, the daemon is " + snap.status.ServerVersion} {
		if !strings.Contains(old, want) {
			t.Fatalf("no %q in:\n%s", want, old)
		}
	}
	for _, want := range []string{"[1] flights (", "[2] runs (", "[3] decisions (", "[4] events "} {
		if !strings.Contains(same, want) {
			t.Errorf("the tab bar lacks %q:\n%s", want, same)
		}
	}
	if want := fmt.Sprintf("[3] decisions (%d)", len(snap.decisions.Decisions)); !strings.Contains(same, want) {
		t.Errorf("the tab bar lacks the decisions count %q:\n%s", want, same)
	}
}

// A finished run's stored view says how it ended: the state and reason in its title, and the need
// and reason on the event that ended it; lucy events --run shows the same (D4).
func TestTUIStoredViewSaysWhyARunEnded(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		payload, title, event string
	}{
		{`{"outcome":"failed","reason":"exit status 3"}`, "failed: exit status 3", "failed: exit status 3"},
		{`{"outcome":"needs_owner","need":"harness_login"}`, "needs_owner: harness_login", "needs_owner: need harness_login"},
	} {
		state, reason, _ := strings.Cut(c.title, ": ")
		m := newTUI(tuiClient(t, &tuiDaemon{}), func(string) *exec.Cmd { return nil })
		m.detail = &tuiDetail{run: api.RunInfo{Org: "acme", Run: "f1#1", State: state, Reason: reason}, loaded: true,
			events: []api.EventInfo{{Seq: 4, Type: "run.finished", Actor: "runner/local", Time: at, Payload: json.RawMessage(c.payload)}}}
		m.layoutDetail()
		out := ansi.Strip(m.View().Content)
		if !strings.Contains(out, "acme/f1#1  "+map[string]string{"failed": "✗ ", "needs_owner": "! "}[state]+c.title) || !strings.Contains(out, "    "+c.event) {
			t.Errorf("%s:\n%s", c.title, out)
		}
	}
	var out bytes.Buffer
	page := api.EventsPage{Events: []api.EventInfo{
		{Seq: 5, Type: "run.finished", Stream: "run/acme/f1#1", Time: at, Payload: json.RawMessage(`{"outcome":"failed","reason":"exit status 3"}`)},
		{Seq: 6, Type: "run.finished", Stream: "run/acme/f1#2", Time: at, Payload: json.RawMessage(`{"outcome":"needs_owner","need":"harness_login"}`)},
		{Seq: 7, Type: "run.expired", Stream: "run/acme/f1#3", Time: at, Payload: json.RawMessage(`{"fence":2}`)},
	}}
	writeEvents(&out, page, 0, "acme/f1#1")
	for _, want := range []string{",failed,exit status 3\n", ",needs_owner,need harness_login\n", ",lost,the lease expired: no runner renewed it\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lucy events --run lacks %q:\n%s", want, out.String())
		}
	}
}

// decisionsModel is a dashboard on d, on its decisions view, showing ds.
func decisionsModel(t *testing.T, d *tuiDaemon, ds ...api.CatalogDecision) *tuiModel {
	t.Helper()
	m := newTUI(tuiClient(t, d), func(string) *exec.Cmd { return nil })
	snap := tuiSnap()
	snap.gen, snap.decisions.Decisions = m.gen, ds
	m.Update(snap)
	m.Update(key("3"))
	return m
}

var (
	tuiMerge    = api.CatalogDecision{ID: "DEC-0007", Kind: "merge", Org: "acme", Subject: "f1", Scope: "flight:acme/f1", Summary: "a merge holds"}
	tuiQuestion = api.CatalogDecision{ID: "DEC-0008", Kind: "question", Org: "acme", Subject: "f2", Scope: "flight:acme/f2",
		Summary: "the Pilot asks", Body: "Which\x1b[2K account? (staging (safe) | production)"}
)

// a on a held merge asks y/n; only y sends flights.approve, and the result is shown (issue 258).
func TestTUIApprovesAMergeAfterYes(t *testing.T) {
	d := &tuiDaemon{}
	m := decisionsModel(t, d, tuiMerge)
	if out := screen(m); !strings.Contains(out, "a approve merge") {
		t.Fatalf("the footer lacks the key:\n%s", out)
	}
	for _, no := range []string{"n", "q", "esc"} {
		m.Update(key("a"))
		if out := screen(m); !strings.Contains(out, "approve the merge of acme/f1 (DEC-0007)?  y/n") {
			t.Fatalf("no y/n:\n%s", out)
		}
		if _, cmd := m.Update(key("j")); cmd != nil || m.decide == nil {
			t.Fatal("another key closed the y/n")
		}
		if _, cmd := m.Update(key(no)); cmd != nil || m.decide != nil {
			t.Fatalf("%s did not cancel", no)
		}
	}
	if len(d.sent) != 0 {
		t.Fatalf("sent without a yes: %v", d.sent)
	}
	m.Update(key("a"))
	_, send := m.Update(key("y"))
	if send == nil {
		t.Fatal("y sent nothing")
	}
	if _, reload := m.Update(send()); reload == nil {
		t.Fatal("the dashboard did not read again")
	}
	if want := []string{`flights.approve {"flight":"f1"}`}; !slices.Equal(d.sent, want) {
		t.Fatalf("sent %v", d.sent)
	}
	if out := screen(m); !strings.Contains(out, "approved acme/f1: review") {
		t.Fatalf("no result:\n%s", out)
	}
	d.refuse = "flight f1 holds for no approval"
	m.Update(key("a"))
	_, send = m.Update(key("y"))
	m.Update(send())
	if out := screen(m); !strings.Contains(out, "not approved acme/f1: invalid params: flight f1 holds for no approval") {
		t.Fatalf("no refusal:\n%s", out)
	}
}

// a on a question lists its options; a number picks one and y sends it with questions.answer.
func TestTUIAnswersAQuestionWithAnOfferedOption(t *testing.T) {
	d := &tuiDaemon{}
	m := decisionsModel(t, d, tuiQuestion)
	if out := screen(m); !strings.Contains(out, "a answer") || strings.Contains(out, "a approve") {
		t.Fatalf("the footer:\n%s", out)
	}
	m.Update(key("a"))
	out := screen(m)
	for _, want := range []string{`Which\u001B[2K account?`, "[1] staging (safe)", "[2] production", "1-2 pick"} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %q in:\n%q", want, out)
		}
	}
	// Neither y nor a number out of range sends or picks anything.
	for _, k := range []string{"y", "3"} {
		if _, cmd := m.Update(key(k)); cmd != nil || m.decide == nil || m.decide.answer != "" {
			t.Fatalf("%s: %v", k, m.decide)
		}
	}
	m.Update(key("2"))
	if out := screen(m); !strings.Contains(out, "answer acme/f2 with production?  y/n") || tuiTabs[m.tab] != "decisions" {
		t.Fatalf("no y/n:\n%s", out)
	}
	_, send := m.Update(key("y"))
	if send == nil {
		t.Fatal("y sent nothing")
	}
	m.Update(send())
	if want := []string{`questions.answer {"flight":"f2","answer":"production"}`}; !slices.Equal(d.sent, want) {
		t.Fatalf("sent %v", d.sent)
	}
	if out := screen(m); !strings.Contains(out, "answered acme/f2: flying") {
		t.Fatalf("no result:\n%s", out)
	}
}

// A decision the dashboard cannot settle offers no key and opens nothing; one that closes or changes
// under an open y/n is dropped; the key belongs to the decisions view only.
func TestTUIDecisionKeyOnlyWhereItApplies(t *testing.T) {
	d := &tuiDaemon{}
	for _, c := range []struct{ kind, body, want string }{
		{"question", "Which account?", "offers no options: answer with lucy answer f1 <answer>"},
		{"question", "A? (a | b)\nB? (c | d)", "asks several questions"},
		{"question", "Retry (optional)", "offers no options"},
		{"container", "", "settled outside the dashboard: lucy sandbox confirm"},
	} {
		x := api.CatalogDecision{ID: "DEC-0009", Kind: c.kind, Org: "acme", Subject: "f1", Body: c.body,
			Options: []api.CatalogOption{{ID: "confirm", Description: "lucy sandbox confirm acme down 1"}}}
		m := decisionsModel(t, d, x)
		if out := screen(m); strings.Contains(out, "a answer") || strings.Contains(out, "a approve") {
			t.Errorf("%q: the footer offers a key:\n%s", c.body, out)
		}
		m.width = 200
		if _, cmd := m.Update(key("a")); cmd != nil || m.decide != nil || !strings.Contains(screen(m), c.want) {
			t.Errorf("%q:\n%s", c.body, screen(m))
		}
	}
	m := decisionsModel(t, d, tuiMerge)
	m.Update(key("1"))
	if m.Update(key("a")); m.decide != nil || strings.Contains(screen(m), "a approve") {
		t.Fatal("the key acts outside the decisions view")
	}
	m.Update(key("3"))
	m.Update(key("a"))
	snap := tuiSnap()
	snap.gen = m.gen
	newer := tuiMerge
	newer.ID = "DEC-0010"
	snap.decisions.Decisions = []api.CatalogDecision{newer}
	m.Update(snap)
	if _, cmd := m.Update(key("y")); cmd != nil || m.decide != nil || !strings.Contains(screen(m), "DEC-0007 changed or closed: nothing sent") {
		t.Fatalf("a superseded decision:\n%s", screen(m))
	}
	if len(d.sent) != 0 {
		t.Fatalf("sent %v", d.sent)
	}
}
