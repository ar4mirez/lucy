package main

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/ar4mirez/lucy/internal/api"
)

// The oracle is the TUI cancel flight: c in the flights and runs views asks y/n, then cancels the
// selected flight with flights.cancel, the call lucy cancel makes; the footer lists the key; a flight
// that already finished is refused with a clear message and nothing is sent.

func (d *tuiDaemon) cancelCalls() []api.CancelParams {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.cancels)
}

// tuiCancelModel is a dashboard on d showing snap.
func tuiCancelModel(t *testing.T, d *tuiDaemon, snap tuiSnapshot) *tuiModel {
	t.Helper()
	m := newTUI(tuiClient(t, d), func(string) *exec.Cmd { return exec.Command("true") })
	snap.gen = m.gen
	m.Update(snap)
	return m
}

// feed runs cmd and feeds its message back, as Bubble Tea would, returning the command that follows.
func feed(m *tuiModel, cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	_, next := m.Update(cmd())
	return next
}

func TestTUICancelsAFlightAfterYes(t *testing.T) {
	d := &tuiDaemon{}
	m := tuiCancelModel(t, d, tuiSnap())
	if out := m.render(); !strings.Contains(out, "c cancel flight") {
		t.Fatalf("the footer does not list the cancel key:\n%s", out)
	}
	// n, q and esc leave it alone, and send nothing.
	for _, no := range []string{"n", "q", "esc"} {
		if _, cmd := m.Update(key("c")); cmd != nil || m.confirm == nil {
			t.Fatalf("c did not ask: %v", cmd)
		}
		if out := m.render(); !strings.Contains(out, "cancel flight acme/f1?") || !strings.Contains(out, "y/n") {
			t.Fatalf("no y/n:\n%s", out)
		}
		if _, cmd := m.Update(key("j")); cmd != nil || m.confirm == nil {
			t.Fatal("another key closed the y/n")
		}
		if _, cmd := m.Update(key(no)); cmd != nil || m.confirm != nil {
			t.Fatalf("%s: %v", no, cmd)
		}
		if out := m.render(); !strings.Contains(out, "not cancelled: acme/f1") {
			t.Fatalf("after %s:\n%s", no, out)
		}
	}
	if got := d.cancelCalls(); len(got) != 0 {
		t.Fatalf("a no sent %v", got)
	}
	// y sends it, as lucy cancel does, says what happened, and refreshes.
	m.Update(key("c"))
	_, cmd := m.Update(key("y"))
	if cmd == nil || m.confirm != nil {
		t.Fatal("y sent nothing")
	}
	next := feed(m, cmd)
	if got := d.cancelCalls(); !slices.Equal(got, []api.CancelParams{{Org: "acme", Flight: "f1"}}) {
		t.Fatalf("cancel called with %v", got)
	}
	if out := m.render(); !strings.Contains(out, "cancelled acme/f1: grounded; run acme/f1#2 told to stop") {
		t.Fatalf("after the cancel:\n%s", out)
	}
	if next == nil {
		t.Fatal("a cancel does not refresh")
	} else if _, ok := next().(tuiSnapshot); !ok {
		t.Fatal("a cancel does not refresh")
	}
}

// In the runs view, c cancels the run's flight, naming the run so the daemon cancels nothing if it
// is no longer the current one; an older run of the flight is refused and nothing is sent.
func TestTUICancelsFromTheRunsView(t *testing.T) {
	d := &tuiDaemon{}
	snap := tuiSnap()
	snap.flights.Flights[0].LatestRun = "acme/f1#2"
	m := tuiCancelModel(t, d, snap)
	m.Update(key("2"))
	if out := m.render(); !strings.Contains(out, "c cancel flight") {
		t.Fatalf("the runs footer does not list the cancel key:\n%s", out)
	}
	m.Update(key("j")) // the older run, f1#1
	m.Update(key("c"))
	if m.confirm != nil || !strings.Contains(m.render(), "not cancelled: run acme/f1#1 is not flight acme/f1's current run (run 2)") {
		t.Fatalf("an older run:\n%s", m.render())
	}
	m.Update(key("k")) // the live run, f1#2
	m.Update(key("c"))
	if out := m.render(); !strings.Contains(out, "cancel flight acme/f1#2?") {
		t.Fatalf("no y/n:\n%s", out)
	}
	_, cmd := m.Update(key("y"))
	feed(m, cmd)
	if got := d.cancelCalls(); !slices.Equal(got, []api.CancelParams{{Org: "acme", Flight: "f1", Run: 2}}) {
		t.Fatalf("cancel called with %v", got)
	}
}

// A flight the dashboard shows as finished, or with no run to stop, is refused before any y/n, and
// nothing is sent.
func TestTUIRefusesToCancelAFinishedFlight(t *testing.T) {
	for state, want := range map[string]string{
		"grounded": "not cancelled: flight acme/f1 has already finished (grounded): nothing to cancel",
		"takeoff":  "not cancelled: flight acme/f1 has already finished (takeoff): nothing to cancel",
		"reported": "not cancelled: flight acme/f1 has already finished (reported): nothing to cancel",
		"review":   "not cancelled: flight acme/f1 has a pull request review, no run to cancel",
		"":         "not cancelled: flight acme/f1 is not flown by the Tower",
	} {
		for _, tab := range []string{"1", "2"} {
			d := &tuiDaemon{}
			snap := tuiSnap()
			snap.flights.Flights[0].State = state
			m := tuiCancelModel(t, d, snap)
			m.Update(key(tab))
			if _, cmd := m.Update(key("c")); cmd != nil || m.confirm != nil {
				t.Fatalf("%q, view %s: asked or sent", state, tab)
			}
			if out := m.render(); !strings.Contains(out, want) {
				t.Errorf("%q, view %s: no %q in:\n%s", state, tab, want, out)
			}
			if m.Update(key("y")); m.confirm != nil {
				t.Fatal("y opened something")
			}
			if got := d.cancelCalls(); len(got) != 0 {
				t.Fatalf("%q: a finished flight was sent %v", state, got)
			}
		}
	}
}

// The daemon still decides: a flight that changed since the last refresh is refused by it, and the
// dashboard shows its refusal.
func TestTUIShowsTheDaemonsRefusal(t *testing.T) {
	d := &tuiDaemon{cancelErr: api.FieldError(api.CodeInvalidParams, "flight", "flight acme/f1 has no run to cancel (it is grounded); lucy flights shows its state")}
	m := tuiCancelModel(t, d, tuiSnap())
	m.Update(key("c"))
	_, cmd := m.Update(key("y"))
	feed(m, cmd)
	if out := m.render(); !strings.Contains(out, "not cancelled: acme/f1: invalid params: flight acme/f1 has no run to cancel (it is grounded)") {
		t.Fatalf("the refusal:\n%s", out)
	}
}

// The views without flights do not list the key, and c there says where it works.
func TestTUICancelKeyOnlyWhereFlightsAre(t *testing.T) {
	d := &tuiDaemon{}
	m := tuiCancelModel(t, d, tuiSnap())
	for _, tab := range []string{"3", "4"} {
		m.Update(key(tab))
		if out := m.render(); strings.Contains(out, "c cancel flight") {
			t.Fatalf("view %s lists the cancel key:\n%s", tab, out)
		}
		if m.Update(key("c")); m.confirm != nil || !strings.Contains(m.render(), "pick one in the flights or runs view") {
			t.Fatalf("c in view %s:\n%s", tab, m.render())
		}
	}
	if got := d.cancelCalls(); len(got) != 0 {
		t.Fatalf("sent %v", got)
	}
}
