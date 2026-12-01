package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

// The oracle is LUCY-VIEW-002 and D5: the TUI shows orgs, flights, runs, decisions and events,
// hands off to lucy attach, never owns a session, and only reads; what runs wrote is escaped.

func tuiSnap() tuiSnapshot {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return tuiSnapshot{at: at, status: api.Status{ServerVersion: "1.2.3", EventHead: 9},
		flights: api.FlightList{Flights: []api.FlightInfo{{Org: "acme", Name: "f1", State: "flying", Goal: "fix\x1b]0;owned\x07 it"}}},
		runs: []api.RunInfo{
			{Run: "f1#1", Org: "acme", Flight: "f1", State: "done", Position: 1, Activity: at},
			{Run: "f1#2", Org: "acme", Flight: "f1", State: "leased", Asking: true, Placement: "host", Position: 2, Activity: at},
		},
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
	}
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

func TestTUIShowsEachViewEscaped(t *testing.T) {
	m := newTUI(nil, nil)
	m.Update(tuiSnap())
	out := m.render()
	if !strings.Contains(out, "acme: 1 flights, 1 live runs") || !strings.Contains(out, "1 decisions wait on you") {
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
	// The runs view lists the newest run first: enter attaches to it, then j and enter to the older.
	m.Update(key("2"))
	if out := m.render(); !strings.Contains(out, "leased, asking") || !strings.Contains(out, "enter attach (view-only)") {
		t.Fatalf("runs:\n%s", out)
	}
	if _, cmd := m.Update(key("enter")); cmd == nil {
		t.Fatal("enter on a run did not hand off")
	}
	m.Update(key("j"))
	m.Update(key("enter"))
	if !slices.Equal(asked, []string{"acme/f1#2", "acme/f1#1"}) {
		t.Fatalf("attached to %v", asked)
	}
	// Coming back says the session keeps running.
	m.Update(tuiAttached{})
	if !strings.Contains(m.render(), "detached; the session keeps running") {
		t.Fatalf("after attach:\n%s", m.render())
	}
	if _, cmd := m.Update(key("q")); cmd == nil {
		t.Fatal("q does not quit")
	} else if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("q does not quit")
	}
}

// The attach the TUI hands off to is this lucy's attach on the run, on the same socket, view-only.
func TestTUIAttachCommandIsViewOnly(t *testing.T) {
	cmd := tuiAttachCmd("/opt/lucy", "/run/lucy.sock", "acme/f1#2")
	if !slices.Equal(cmd.Args, []string{"/opt/lucy", "attach", "--socket", "/run/lucy.sock", "acme/f1#2"}) || slices.Contains(cmd.Args, "--input") {
		t.Fatalf("attach command %v", cmd.Args)
	}
}

// A refresh reads only: status, flights, runs, decisions and events.
func TestTUIRefreshOnlyReads(t *testing.T) {
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	d := &tuiDaemon{}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: d, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c := client.New(sock, "lucy-tui-test", "test")
	defer c.Close()
	s := readSnapshot(context.Background(), c)
	if s.err != nil {
		t.Fatal(s.err)
	}
	d.mu.Lock()
	calls := slices.Clone(d.calls)
	d.mu.Unlock()
	want := []string{api.MethodStatus, api.MethodFlights, api.MethodRuns, api.MethodDecList, api.MethodEvents}
	if !slices.Equal(calls, want) {
		t.Fatalf("a refresh called %v", calls)
	}
}

// tuiDaemon answers the TUI's reads with empty results and records the methods called.
type tuiDaemon struct {
	mu    sync.Mutex
	calls []string
}

func (d *tuiDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	d.mu.Lock()
	d.calls = append(d.calls, req.Method)
	d.mu.Unlock()
	results := map[string]any{api.MethodStatus: api.Status{EventHead: 3}, api.MethodFlights: api.FlightList{}, api.MethodRuns: api.RunsPage{},
		api.MethodDecList: api.CatalogList{}, api.MethodEvents: api.EventsPage{}}
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": results[req.Method]})
}
