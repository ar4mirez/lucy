package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
)

// The oracle is the redesign's second step: a header and tab bar, tables whose columns drop by
// priority at under 100 and under 60 columns, no tab bar under 12 rows, and the selected flight's
// path, drawn from its state and nothing else. No line is wider than the terminal.

func frameModel(t *testing.T, mode string, width, height int) *tuiModel {
	t.Helper()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m := newTUI(nil, nil)
	m.version = "1.2.3"
	m.setTheme(mode, "", false)
	m.width, m.height = width, height
	s := tuiSnap()
	s.flights.Flights = []api.FlightInfo{
		{Org: "acme", Name: "rate-limit", State: "holding", Shape: "ship", Runway: "api", Autonomy: "owner", Runs: 1, CostMicros: 910000,
			Goal: "Limit login attempts per account, and say so to the user in the 漢字 form", Ready: api.ConditionInfo{Status: "True"}},
		{Org: "acme", Name: "fix-login", State: "flying", Shape: "ship", Runway: "api", Autonomy: "green", Runs: 2, Goal: "Stop the session expiring early"},
		{Org: "globex", Name: "a-flight-with-a-very-long-name-indeed", State: "grounded", Reason: "cancelled\x1b[2K", Shape: "ship"},
	}
	s.runs = []api.RunInfo{{Run: "fix-login#2", Org: "acme", State: "leased", Asking: true, Placement: "container", PR: 41, Position: 2, Activity: at}}
	s.decisions.Decisions = []api.CatalogDecision{{ID: "DEC-0142", Kind: "merge", Org: "acme", Subject: "rate-limit",
		Scope: "flight:acme/rate-limit", Lifecycle: "open", Summary: "waits for your approval"}}
	m.Update(s)
	return m
}

// fits fails on a frame wider or taller than its terminal.
func fits(t *testing.T, m *tuiModel, out string) {
	t.Helper()
	lines := strings.Split(out, "\n")
	if len(lines) > m.height {
		t.Errorf("%dx%d: %d lines:\n%s", m.width, m.height, len(lines), ansi.Strip(out))
	}
	for _, l := range lines {
		if w := lipgloss.Width(l); w > m.width {
			t.Errorf("%dx%d: a line %d wide: %q", m.width, m.height, w, ansi.Strip(l))
		}
	}
}

// boxed is what the box titled title says, its lines joined and its spaces folded.
func boxed(t *testing.T, out, title string) string {
	t.Helper()
	lines := strings.Split(ansi.Strip(out), "\n")
	for i, l := range lines {
		at := strings.Index(l, "╭─ "+title+" ")
		if at < 0 {
			continue
		}
		x := lipgloss.Width(l[:at])
		w := lipgloss.Width(l[at:strings.Index(l[at:], "╮")+at]) + 1
		var words []string
		for _, l := range lines[i+1:] {
			cell := ansi.Cut(l, x, x+w)
			if strings.HasPrefix(cell, "╰") {
				return strings.Join(words, " ")
			}
			words = append(words, strings.Fields(strings.Trim(cell, "│"))...)
		}
	}
	t.Fatalf("no box %q in:\n%s", title, ansi.Strip(out))
	return ""
}

// columns is the table's column titles.
func columns(m *tuiModel) []string {
	head, _ := m.table()
	return strings.Fields(head)
}

func TestTUIColumnsDropByWidth(t *testing.T) {
	want := map[string]map[int]string{
		"1": {140: "FLIGHT STATE READY RUNS COST", 100: "FLIGHT STATE COST", 80: "FLIGHT STATE READY RUNS COST", 50: "FLIGHT STATE COST"},
		"2": {140: "RUN STATE WHERE LAST RESULT", 100: "RUN STATE LAST", 80: "RUN STATE WHERE LAST RESULT", 50: "RUN STATE LAST"},
		"3": {140: "ID STATE SCOPE SUMMARY", 100: "ID STATE SCOPE", 80: "ID STATE SCOPE SUMMARY", 50: "ID STATE SCOPE"},
		"4": {140: "SEQ TIME TYPE STREAM", 100: "SEQ TIME TYPE STREAM", 80: "SEQ TIME TYPE STREAM", 50: "TIME TYPE STREAM"},
	}
	for view, byWidth := range want {
		for _, width := range []int{140, 100, 80, 60, 50} {
			for _, mode := range []string{tuiThemeDark, tuiThemeMono} {
				m := frameModel(t, mode, width, 30)
				m.Update(key(view))
				w := width
				if w == 60 {
					w = 80 // 60 is the narrowest of the middle class
				}
				if got := strings.Join(columns(m), " "); got != byWidth[w] {
					t.Errorf("view %s at %d: columns %q, want %q", view, width, got, byWidth[w])
				}
				out := m.render()
				fits(t, m, out)
				if hasColor(out) != (mode == tuiThemeDark) {
					t.Errorf("view %s %s at %d: colour is %v", view, mode, width, hasColor(out))
				}
				plain := ansi.Strip(out)
				for _, s := range []string{"▌lucy", "1 need you", "1 live", "[" + view + "] " + tuiTabs[m.tab], "▌ "} {
					if !strings.Contains(plain, s) {
						t.Errorf("view %s at %d lacks %q:\n%s", view, width, s, plain)
					}
				}
			}
		}
	}
}

// The name and the state stay whole where they fit; the goal gives way first.
func TestTUIFlightRows(t *testing.T) {
	m := frameModel(t, tuiThemeDark, 100, 30)
	for _, width := range []int{100, 80, 60} {
		m.width = width
		out := screen(m)
		for _, s := range []string{"▌ acme/rate-limit", "‖ holding", "$0.91", "▶ flying", "■ grounded"} {
			if !strings.Contains(out, s) {
				t.Errorf("at %d, no %q:\n%s", width, s, out)
			}
		}
		// The selected flight's goal shows at every width: under the list, or in the pane beside it.
		want := "acme/rate-limit  ‖ holding  \"Limit login"
		if width >= tuiWide {
			want = "│ \"Limit login"
		}
		if !strings.Contains(out, want) {
			t.Errorf("at %d, no goal:\n%s", width, out)
		}
	}
}

func TestTUIShortTerminalDropsTheTabBar(t *testing.T) {
	m := frameModel(t, tuiThemeDark, 80, 11)
	out := screen(m)
	fits(t, m, m.render())
	if strings.Contains(out, "[2]") || strings.Contains(out, "───") {
		t.Fatalf("a tab bar or a path under 12 rows:\n%s", out)
	}
	for _, s := range []string{"flights (3)", "▌ acme/rate-limit", "? help"} {
		if !strings.Contains(out, s) {
			t.Fatalf("no %q:\n%s", s, out)
		}
	}
	m.height = 12
	if out := screen(m); !strings.Contains(out, "[2]") {
		t.Fatalf("no tab bar at 12 rows:\n%s", out)
	}
}

// A confirmation is wrapped, never cut, and every line of it is on the screen.
func TestTUIConfirmationsShowWhole(t *testing.T) {
	for _, width := range []int{100, 80, 60, 40} {
		m := frameModel(t, tuiThemeDark, width, 14)
		m.Update(key("j"))
		m.Update(key("c"))
		out := m.render()
		fits(t, m, out)
		if got, want := boxed(t, out, "cancel"), strings.Join(strings.Fields(m.confirm.prompt()), " "); got != want {
			t.Errorf("at %d the question is not whole:\n%s", width, ansi.Strip(out))
		}
		m.Update(key("n"))
		m.Update(key("3"))
		m.Update(key("a"))
		out = m.render()
		fits(t, m, out)
		if !strings.Contains(ansi.Strip(out), "y/n") {
			t.Errorf("at %d no y/n:\n%s", width, ansi.Strip(out))
		}
	}
}

func TestTUIFlightTrack(t *testing.T) {
	m := newTUI(nil, nil)
	for _, c := range []struct {
		shape, state, marks, names, note string
	}{
		{"ship", "dispatched", "▶┄○┄○┄○┄○", "dispatch fly review hold takeoff", ""},
		{"ship", "flying", "●━▶┄○┄○┄○", "dispatch fly review hold takeoff", ""},
		{"ship", "asking", "●━?┄○┄○┄○", "dispatch fly review hold takeoff", "asking: waits on your answer"},
		{"ship", "review", "●━●━▶┄○┄○", "dispatch fly review hold takeoff", ""},
		{"ship", "holding", "●━●━●━‖┄○", "dispatch fly review hold takeoff", "holding: waits on your approval"},
		{"ship", "takeoff", "●━●━●━○━●", "dispatch fly review hold takeoff", ""},
		{"ship", "grounded", "○┄○┄○┄○┄○", "dispatch fly review hold takeoff", "grounded: where on the path it stopped is not recorded"},
		{"ship", "outside", "○┄○┄○┄○┄○", "dispatch fly review hold takeoff", "merged outside lucy, not by this path"},
		{"ship", "new", "○┄○┄○┄○┄○", "dispatch fly review hold takeoff", "state new is not on the path"},
		{"research", "flying", "●━▶┄○", "dispatch fly report", ""},
		{"research", "reported", "●━●━●", "dispatch fly report", ""},
		{"ship", "pushed", "●━●━●", "dispatch fly pushed", ""},
		{"hold", "review", "●━▶┄○┄○", "dispatch review hold takeoff", ""},
		{"ship", "", "", "", "not flown by the Tower"},
	} {
		out := m.track(api.FlightInfo{Shape: c.shape, State: c.state}, 80)
		for i := range out {
			out[i] = ansi.Strip(out[i])
		}
		var want []string
		if c.marks != "" {
			// A leg is as long as the width allows: compare it as one rune.
			out[0] = string(slices.Compact([]rune(out[0])))
			out[1] = strings.Join(strings.Fields(out[1]), " ")
			want = []string{c.marks, c.names}
		}
		if c.note != "" {
			want = append(want, c.note)
		}
		if !slices.Equal(out, want) {
			t.Errorf("%s %s: %q, want %q", c.shape, c.state, out, want)
		}
	}
	// Narrow, it is told in words; a reason is escaped; --ascii draws it in plain characters.
	for waiting, want := range map[string]string{
		"resource policy deferred dispatch: daily_budget":            "deferred by the resource policy",
		"waiting on you: no runner is serving org acme, so it waits": "waiting: no runner",
	} {
		out := m.track(api.FlightInfo{Shape: "ship", State: "flying", Waiting: waiting}, 80)
		if note := ansi.Strip(out[len(out)-1]); note != want {
			t.Errorf("a flight with %q is noted %q, want %q", waiting, note, want)
		}
	}
	got := ansi.Strip(strings.Join(m.track(api.FlightInfo{State: "review"}, 30), "\n"))
	if got != "step 3 of 5: review" {
		t.Errorf("narrow: %q", got)
	}
	got = ansi.Strip(strings.Join(m.track(api.FlightInfo{State: "grounded", Reason: "x\x1b[2K"}, 80), "\n"))
	if !strings.Contains(got, `(x\u001B[2K)`) || strings.Contains(got, "x\x1b[2K") {
		t.Errorf("a reason: %q", got)
	}
	m.setTheme(tuiThemeDark, "", true)
	got = ansi.Strip(m.track(api.FlightInfo{State: "holding"}, 80)[0])
	if string(slices.Compact([]rune(got))) != "*-*-*-=.o" {
		t.Errorf("ascii: %q", got)
	}
}

// Tabs in a goal read as space: every line of the two panes keeps each border in its column, and the
// ? page's descriptions start in one column in each group (issue 268).
func TestTUITabsKeepTheLayout(t *testing.T) {
	for _, width := range []int{140, 100} {
		m := frameModel(t, tuiThemeDark, width, 30)
		m.snap.flights.Flights[0].Goal = strings.Repeat("Limit\tlogin attempts\tper account\t", 6)
		out := screen(m)
		if strings.Contains(out, "\t") || strings.Contains(out, `\u0009`) {
			t.Errorf("%d: a tab is shown:\n%s", width, out)
		}
		left := m.listWidth()
		for _, l := range strings.Split(out, "\n") {
			if !strings.ContainsAny(l, "│╭╰") {
				continue
			}
			for _, x := range []int{0, left - 1, left + 1, width - 1} {
				if c := ansi.Cut(l, x, x+1); !strings.Contains("│╭╮╰╯", c) || c == "" {
					t.Errorf("%d: no border at column %d: %q", width, x, l)
				}
			}
		}

		m.height = 60
		m.Update(key("?"))
		help := ansi.Strip(m.renderHelp())
		at := map[string]int{}
		for _, l := range strings.Split(help, "\n") {
			for _, desc := range []string{"a live run", "approve the merge", "cancel the flight (", "refresh"} {
				if i := strings.Index(l, desc); i >= 0 {
					at[desc] = lipgloss.Width(l[:i])
				}
			}
		}
		if strings.Contains(help, "\t") || len(at) != 4 || at["approve the merge"] != at["a live run"] ||
			at["cancel the flight ("] != at["a live run"] || at["refresh"] != at["a live run"] {
			t.Errorf("%d: the help rows do not align %v:\n%s", width, at, help)
		}
	}
}
