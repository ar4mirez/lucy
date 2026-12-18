package main

import (
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
)

// The dashboard's motion, all of it, and subtle: a spinner in place of a running run's glyph, and a
// short highlight on a row whose state changed at a refresh. The spinner ticks only while such a run
// is on the screen, so an idle dashboard redraws nothing between refreshes. --no-motion turns both
// off.

// tuiLit is how long a changed row stays highlighted: less than a refresh apart.
const tuiLit = 1200 * time.Millisecond

type tuiMotion struct {
	on      bool
	spin    spinner.Model
	visible bool // a running run's chip is on the screen
	ticking bool // one chain of spinner ticks is under way
	// states is each listed item's state at the last good refresh, and lit the ones it changed.
	states map[string]string
	lit    map[string]bool
	seq    int // names the latest highlight, so an earlier one's end clears nothing
}

type tuiUnlit struct{ seq int }

func newTUIMotion(on, ascii bool) tuiMotion {
	frames := spinner.MiniDot
	if ascii {
		frames = spinner.Line
	}
	frames.FPS = time.Second / 8
	return tuiMotion{on: on, spin: spinner.New(spinner.WithSpinner(frames))}
}

// spins is whether r's chip moves: a run a Pilot is working, not one that is queued or that waits on
// an answer.
func (m *tuiModel) spins(r api.RunInfo) bool {
	return m.motion.on && r.State == "leased" && !r.Asking
}

// runChip is a run's state chip, its glyph spinning while the run works.
func (m *tuiModel) runChip(r api.RunInfo) string {
	if !m.spins(r) {
		return m.theme.runChip(r)
	}
	frame := m.motion.spin.View()
	return m.theme.render(tuiChip{frame, frame, toneLive}, r.State)
}

// spinnerShown is whether the screen as it would be drawn now holds a spinning chip: a run scrolled
// out of the list, behind the ? page or in another view does not count.
func (m *tuiModel) spinnerShown() bool {
	if !m.motion.on || m.help || m.detail != nil {
		return false
	}
	for _, r := range m.snap.runs {
		if m.spins(r) {
			return strings.Contains(ansi.Strip(m.render()), m.motion.spin.View()+" "+r.State)
		}
	}
	return false
}

// syncSpinner starts the ticks when a running run has come on screen.
func (m *tuiModel) syncSpinner() tea.Cmd {
	m.motion.visible = m.spinnerShown()
	if !m.motion.visible || m.motion.ticking {
		return nil
	}
	m.motion.ticking = true
	return m.motion.spin.Tick
}

// tickSpinner moves the spinner one frame, or ends the ticks when nothing that spins is on screen.
func (m *tuiModel) tickSpinner(msg spinner.TickMsg) tea.Cmd {
	if !m.motion.visible {
		m.motion.ticking = false
		return nil
	}
	var cmd tea.Cmd
	m.motion.spin, cmd = m.motion.spin.Update(msg)
	return cmd
}

// states is the state of every item a list shows one for, keyed as rowKeys keys its rows.
func (s tuiSnapshot) states() map[string]string {
	out := map[string]string{}
	for _, f := range s.flights.Flights {
		out["flights "+f.Org+"/"+f.Name] = f.State
	}
	for _, r := range s.runs {
		state := r.State
		if r.Asking {
			state += ", asking"
		}
		out["runs "+r.Org+"/"+r.Run] = state
	}
	for _, d := range s.decisions.Decisions {
		out["decisions "+d.ID] = d.Lifecycle
	}
	return out
}

// lightChanges highlights the items whose state differs from the last good refresh. An item not
// listed then has not changed, and a failed refresh is not compared.
func (m *tuiModel) lightChanges(s tuiSnapshot) tea.Cmd {
	if !m.motion.on || s.err != nil {
		return nil
	}
	before, now := m.motion.states, s.states()
	m.motion.states = now
	lit := map[string]bool{}
	for k, state := range now {
		if was, ok := before[k]; ok && was != state {
			lit[k] = true
		}
	}
	if len(lit) == 0 {
		return nil
	}
	m.motion.lit = lit
	m.motion.seq++
	seq := m.motion.seq
	return tea.Tick(tuiLit, func(time.Time) tea.Msg { return tuiUnlit{seq} })
}

// rowKeys is each row's key in the current view, or nil where rows have no state.
func (m *tuiModel) rowKeys() []string {
	if len(m.motion.lit) == 0 {
		return nil
	}
	var out []string
	switch tab := tuiTabs[m.tab]; tab {
	case "flights", "decisions":
		for i := range m.rows() {
			out = append(out, tab+" "+m.itemKey(i))
		}
	case "runs":
		for _, r := range m.runsNewestFirst() {
			out = append(out, tab+" "+r.Org+"/"+r.Run)
		}
	}
	return out
}
