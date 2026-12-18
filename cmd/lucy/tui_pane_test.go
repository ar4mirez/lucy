package main

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
)

// The oracle is the redesign's third step: from 100 columns the flights, decisions and events views
// are a list and the selected item's detail, under 100 one pane where enter opens the detail; a y/n
// or a picker is a box shown whole, or nothing is sent.

func TestTUIPanesByWidth(t *testing.T) {
	for _, c := range []struct{ view, list, detail, inDetail string }{
		{"1", "Flights", "Flight", "runway   api"},
		{"3", "Waiting on you", "Merge", "waits for your approval"},
		{"4", "Events · latest 20", "Event", "actor    runner/local"},
	} {
		for _, width := range []int{140, 100, 80, 60} {
			m := frameModel(t, tuiThemeDark, width, 30)
			m.Update(key(c.view))
			out := screen(m)
			fits(t, m, m.render())
			two := width >= 100
			if got := strings.Contains(out, "╭─ "+c.list+" ") && strings.Contains(out, "╭─ "+c.detail+" "); got != two {
				t.Errorf("view %s at %d: two panes is %v:\n%s", c.view, width, got, out)
			}
			if two {
				if !strings.Contains(out, c.inDetail) || strings.Contains(out, "enter details") {
					t.Errorf("view %s at %d:\n%s", c.view, width, out)
				}
				// Enter does nothing where the detail already shows.
				if _, cmd := m.Update(key("enter")); cmd != nil || screen(m) != out {
					t.Errorf("view %s at %d: enter acted", c.view, width)
				}
				continue
			}
			if !strings.Contains(out, "enter details") {
				t.Errorf("view %s at %d: no enter in the footer:\n%s", c.view, width, out)
			}
			m.Update(key("enter"))
			opened := screen(m)
			fits(t, m, m.render())
			if !strings.Contains(opened, "╭─ "+c.detail+" ") || !strings.Contains(opened, c.inDetail) || strings.Contains(opened, "▌ a") {
				t.Errorf("view %s at %d, opened:\n%s", c.view, width, opened)
			}
			for _, back := range []string{"q", "esc"} {
				m.Update(key("enter"))
				if _, cmd := m.Update(key(back)); cmd != nil || screen(m) != out {
					t.Errorf("view %s at %d: %s does not go back:\n%s", c.view, width, back, screen(m))
				}
			}
			if _, cmd := m.Update(key("q")); cmd == nil {
				t.Errorf("view %s at %d: q does not quit from the list", c.view, width)
			}
		}
	}
}

// The detail follows the cursor, and an opened one follows its item across a refresh, so a key never
// acts on another item than the one shown.
func TestTUIDetailFollowsItsItem(t *testing.T) {
	m := frameModel(t, tuiThemeDark, 120, 30)
	m.Update(key("j"))
	if out := screen(m); !strings.Contains(out, "│ acme/fix-login  ▶ flying") {
		t.Fatalf("the pane does not follow the cursor:\n%s", out)
	}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m.Update(key("enter"))
	snap := m.snap
	snap.flights.Flights = slices.Clone(snap.flights.Flights)
	slices.Reverse(snap.flights.Flights)
	m.Update(snap)
	if m.snap.flights.Flights[m.cursor].Name != "fix-login" {
		t.Fatalf("cursor %d left the opened flight", m.cursor)
	}
	m.Update(key("c"))
	if m.confirm == nil || m.confirm.flight != "fix-login" {
		t.Fatalf("c asks about %v", m.confirm)
	}
	m.Update(key("n"))
	snap.flights.Flights = snap.flights.Flights[:1]
	m.Update(snap)
	if out := screen(m); m.opened != "" || !strings.Contains(out, "acme/fix-login is no longer listed") {
		t.Fatalf("a gone flight:\n%s", out)
	}
}

// j and k scroll an opened detail; a long one says how much is left, and escapes what runs wrote.
func TestTUIDetailScrollsAndEscapes(t *testing.T) {
	m := frameModel(t, tuiThemeDark, 80, 16)
	snap := m.snap
	payload, err := json.Marshal(map[string]any{"text": strings.Repeat("line\n", 40) + "last \x1b[2K", "fence": 2})
	if err != nil {
		t.Fatal(err)
	}
	snap.events.Events = []api.EventInfo{{Seq: 9, Type: "run.event", Stream: "run/acme/f1#2", Payload: payload}}
	m.Update(snap)
	m.Update(key("4"))
	m.Update(key("enter"))
	if out := screen(m); !strings.Contains(out, "more lines") {
		t.Fatalf("no count of the rest:\n%s", out)
	}
	for range 100 {
		m.Update(key("j"))
	}
	out := m.render()
	fits(t, m, out)
	if !strings.Contains(ansi.Strip(out), `last \u001B[2K`) || strings.Contains(out, "last \x1b[2K") {
		t.Fatalf("the end:\n%q", out)
	}
	m.Update(key("k"))
	if m.cursor != 0 || m.opened == "" {
		t.Fatal("k left the detail")
	}
}

// boxModel is a dashboard on d on its decisions view, showing x at this size.
func boxModel(t *testing.T, d *tuiDaemon, x api.CatalogDecision, width, height int) *tuiModel {
	t.Helper()
	m := decisionsModel(t, d, x)
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	return m
}

func TestTUIConfirmationBoxes(t *testing.T) {
	long := tuiQuestion
	long.Body = "Which account should the export use, given " + strings.Repeat("a very long reason ", 40) +
		"(the staging one that we set up last week for this | production)"
	for _, width := range []int{140, 100, 80, 60} {
		d := &tuiDaemon{}
		m := boxModel(t, d, tuiMerge, width, 30)
		m.Update(key("a"))
		out := m.render()
		fits(t, m, out)
		if got := boxed(t, out, "Merge"); !strings.HasSuffix(got, "approve the merge of acme/f1 (DEC-0007)? y/n") {
			t.Errorf("merge at %d: %q", width, got)
		}
		// Two panes keep the list beside the box.
		if got := strings.Contains(ansi.Strip(out), "╭─ Waiting on you "); width >= 100 && !got {
			t.Errorf("merge at %d hides the list:\n%s", width, ansi.Strip(out))
		}

		m = boxModel(t, d, long, width, 16)
		m.Update(key("a"))
		out = m.render()
		fits(t, m, out)
		got := boxed(t, out, "Question")
		for _, want := range []string{"Which account", "(lucy questions shows it all)", "[1] the staging one that we set up last week for this", "[2] production", "1-2 pick", "esc cancel"} {
			if !strings.Contains(got, want) {
				t.Errorf("question at %d lacks %q: %q", width, want, got)
			}
		}
		m.Update(key("1"))
		out = m.render()
		fits(t, m, out)
		if got := boxed(t, out, "Question"); !strings.HasSuffix(got, "answer acme/f2 with the staging one that we set up last week for this? y/n") {
			t.Errorf("answer at %d: %q", width, got)
		}
		if len(d.sent) != 0 {
			t.Fatalf("sent %v", d.sent)
		}
		_, send := m.Update(key("y"))
		if send == nil {
			t.Fatalf("at %d y sent nothing", width)
		}
		send()
		if len(d.sent) != 1 {
			t.Fatalf("sent %v", d.sent)
		}
	}
}

// While the terminal cannot show the whole question, y sends nothing; once it can, y sends.
func TestTUINothingIsSentFromABoxThatDoesNotFit(t *testing.T) {
	for _, size := range [][2]int{{80, 3}, {tuiBoxMin - 1, 30}} {
		d := &tuiDaemon{}
		m := boxModel(t, d, tuiMerge, size[0], size[1])
		m.Update(key("a"))
		cancel := tuiCancelModel(t, d, tuiSnap())
		cancel.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		cancel.Update(key("c"))
		for _, m := range []*tuiModel{m, cancel} {
			out := m.render()
			fits(t, m, out)
			if !strings.Contains(ansi.Strip(out), "too small") || strings.Contains(ansi.Strip(out), "y/n") {
				t.Errorf("%v:\n%s", size, ansi.Strip(out))
			}
			if _, cmd := m.Update(key("y")); cmd != nil || !m.confirming() {
				t.Fatalf("%v: y sent from a box that does not show", size)
			}
		}
		m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
		if _, cmd := m.Update(key("y")); cmd == nil {
			t.Fatal("y sends nothing once the box shows")
		}
		cancel.Update(key("n"))
		if cancel.confirming() || len(d.sent) != 0 || len(d.cancelCalls()) != 0 {
			t.Fatalf("sent %v %v", d.sent, d.cancelCalls())
		}
	}
}

// Enter in the runs view still attaches or shows the run, at every width.
func TestTUIEnterOnRunsAtEveryWidth(t *testing.T) {
	for _, width := range []int{140, 100, 80, 60} {
		asked := 0
		m := frameModel(t, tuiThemeDark, width, 30)
		m.attach = func(string) *exec.Cmd { asked++; return exec.Command("true") }
		m.Update(key("2"))
		if out := screen(m); strings.Contains(out, "╭─ Live") != (width >= tuiWide) || !strings.Contains(out, "enter attach") {
			t.Errorf("runs at %d:\n%s", width, out)
		}
		if _, cmd := m.Update(key("enter")); cmd == nil || asked != 1 {
			t.Errorf("at %d enter did not attach", width)
		}
	}
}
