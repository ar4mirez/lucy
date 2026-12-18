package main

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/spinner"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
)

// The oracle is the redesign's last step: the spinner ticks only while a running run is on the
// screen, a row whose state changed at a refresh is highlighted and then is not, and --no-motion
// turns both off.

func motionSnap(state string) tuiSnapshot {
	s := tuiSnap()
	s.flights.Flights = []api.FlightInfo{{Org: "acme", Name: "f1", State: "flying"}}
	s.runs = []api.RunInfo{{Run: "f1#1", Org: "acme", Flight: "f1", State: state, Position: 1,
		Activity: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}}
	return s
}

// tick delivers one spinner tick and reports whether another follows.
func tick(m *tuiModel) bool {
	_, cmd := m.Update(m.motion.spin.Tick())
	return cmd != nil
}

func TestTUISpinnerTicksOnlyWhileARunningRunIsShown(t *testing.T) {
	for _, ascii := range []bool{false, true} {
		m := newTUI(nil, nil)
		m.setTheme(tuiThemeDark, "", ascii)
		m.motion = newTUIMotion(true, ascii)
		m.width = 80
		m.Update(motionSnap("leased"))
		if m.motion.ticking {
			t.Fatal("ticks on the flights view, which shows no run")
		}
		if _, cmd := m.Update(key("2")); cmd == nil || !m.motion.ticking {
			t.Fatal("a running run is on screen and nothing ticks")
		}
		first := m.motion.spin.View()
		if !strings.Contains(screen(m), first+" leased") {
			t.Fatalf("no spinning chip:\n%s", screen(m))
		}
		if !tick(m) || m.motion.spin.View() == first {
			t.Fatal("the spinner did not move")
		}
		if ascii && !strings.ContainsAny(m.motion.spin.View(), `|/-\`) {
			t.Fatalf("--ascii spins with %q", m.motion.spin.View())
		}
		// Another view, and the ? page: the next tick is the last.
		for _, away := range [][2]string{{"3", "2"}, {"?", "?"}} {
			m.Update(key(away[0]))
			if tick(m) || m.motion.ticking {
				t.Fatalf("still ticking after %q", away[0])
			}
			if _, cmd := m.Update(key(away[1])); cmd == nil || !m.motion.ticking {
				t.Fatalf("no ticks back from %q", away[0])
			}
		}
		// Leaving and coming back before the tick arrives keeps the one chain.
		m.Update(key("3"))
		if _, cmd := m.Update(key("2")); cmd != nil {
			t.Fatal("a second chain of ticks")
		}
		// The run ends.
		m.Update(motionSnap("done"))
		if tick(m) {
			t.Fatal("ticking with no running run")
		}
	}
}

// A run that is queued or asking does not spin, and one scrolled out of the list does not count.
func TestTUISpinnerStaysStillWithoutAShownRunningRun(t *testing.T) {
	for _, s := range []tuiSnapshot{motionSnap("queued"), motionSnap("done"), tuiSnap()} {
		m := newTUI(nil, nil)
		m.Update(s)
		m.Update(key("2"))
		if m.motion.ticking {
			t.Errorf("ticks for %+v", s.runs)
		}
	}
	// The running run heads the list; the cursor at the bottom scrolls it away.
	s := motionSnap("leased")
	for i := 2; i <= 40; i++ {
		s.runs = append(s.runs, api.RunInfo{Run: fmt.Sprintf("f1#%d", i), Org: "acme", State: "done", Position: int64(i)})
	}
	m := newTUI(nil, nil)
	m.width, m.height = 80, 14
	m.Update(s)
	m.Update(key("2"))
	if !m.motion.ticking {
		t.Fatal("does not tick")
	}
	for range 40 {
		m.Update(key("j"))
	}
	if tick(m) || m.motion.visible {
		t.Fatalf("ticks for a run that is not shown:\n%s", screen(m))
	}
}

// line is the drawn line that names what, with its styling.
func line(t *testing.T, m *tuiModel, what string) string {
	t.Helper()
	for _, l := range strings.Split(m.render(), "\n") {
		if strings.Contains(ansi.Strip(l), what) {
			return l
		}
	}
	t.Fatalf("no %q in:\n%s", what, screen(m))
	return ""
}

func TestTUIHighlightsAChangedRowBriefly(t *testing.T) {
	two := func(first, second string) tuiSnapshot {
		s := tuiSnap()
		s.flights.Flights = []api.FlightInfo{{Org: "acme", Name: "f1", State: first}, {Org: "acme", Name: "f2", State: second}}
		return s
	}
	// Mono and NO_COLOR keep the highlight, in bold and underline.
	for _, mode := range []string{tuiThemeDark, tuiThemeLight, tuiThemeMono} {
		m := newTUI(nil, nil)
		m.setTheme(mode, "", false)
		m.width = 80
		m.Update(two("flying", "flying"))
		if len(m.motion.lit) != 0 {
			t.Fatal("the first read is highlighted")
		}
		plain := line(t, m, "acme/f2 ")
		m.Update(two("flying", "review"))
		if !m.motion.lit["flights acme/f2"] || len(m.motion.lit) != 1 {
			t.Fatalf("lit %v", m.motion.lit)
		}
		changed := line(t, m, "acme/f2 ")
		if changed == plain || !strings.HasPrefix(changed, "  \x1b[") {
			t.Fatalf("%s: the changed row is not highlighted: %q", mode, changed)
		}
		m.Update(two("flying", "review")) // unchanged: the highlight stays until its end
		if len(m.motion.lit) != 1 {
			t.Fatal("an unchanged refresh ended the highlight")
		}
		m.Update(tuiUnlit{m.motion.seq - 1})
		if len(m.motion.lit) != 1 {
			t.Fatal("an earlier highlight's end cleared this one")
		}
		m.Update(tuiUnlit{m.motion.seq})
		if len(m.motion.lit) != 0 || strings.HasPrefix(line(t, m, "acme/f2 "), "  \x1b[1") {
			t.Fatalf("%s: the highlight did not clear: %q", mode, line(t, m, "acme/f2 "))
		}
		// A failed refresh is not compared; the next good one is, with the last good one.
		bad := two("flying", "flying")
		bad.flights, bad.err = api.FlightList{}, errors.New("down")
		m.Update(bad)
		m.Update(two("holding", "review"))
		if !m.motion.lit["flights acme/f1"] || len(m.motion.lit) != 1 {
			t.Fatalf("after an error: lit %v", m.motion.lit)
		}
		// The selected row keeps its selection and is underlined.
		selected := line(t, m, "acme/f1 ")
		m.Update(tuiUnlit{m.motion.seq})
		if selected == line(t, m, "acme/f1 ") {
			t.Fatalf("%s: the selected changed row looks the same", mode)
		}
	}
}

// Runs and decisions light too: a run that starts asking, a decision that is answered.
func TestTUIHighlightsRunsAndDecisions(t *testing.T) {
	m := newTUI(nil, nil)
	m.Update(tuiSnap())
	s := tuiSnap()
	s.runs[0].Asking = true
	s.decisions.Decisions[0].Lifecycle = "answered"
	m.Update(s)
	if !m.motion.lit["runs acme/f1#1"] || !m.motion.lit["decisions DEC-7"] {
		t.Fatalf("lit %v", m.motion.lit)
	}
}

func TestTUINoMotion(t *testing.T) {
	m := newTUI(nil, nil)
	m.motion = newTUIMotion(false, false)
	m.Update(motionSnap("queued"))
	m.Update(key("2"))
	m.Update(motionSnap("leased"))
	if m.motion.ticking || len(m.motion.lit) != 0 {
		t.Fatalf("ticking %v, lit %v", m.motion.ticking, m.motion.lit)
	}
	if !strings.Contains(screen(m), "▶ leased") {
		t.Fatalf("no still glyph:\n%s", screen(m))
	}
	if _, cmd := m.Update(spinner.TickMsg{}); cmd != nil {
		t.Fatal("a tick started a chain")
	}
	var out, errOut bytes.Buffer
	if code := runTUI([]string{"--no-motion", "--socket", filepath.Join(t.TempDir(), "none.sock")}, &out, &errOut); code == 2 {
		t.Fatalf("--no-motion is not a flag: %s", errOut.String())
	}
}
