package main

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/ar4mirez/lucy/internal/api"
)

// A state chip is a glyph and the state's own word, the one the CLI prints, so a state reads without
// colour. --ascii swaps the glyphs for plain characters.

type tuiChip struct {
	glyph, ascii string
	tone         func(tuiTheme) lipgloss.Style
}

func toneLive(t tuiTheme) lipgloss.Style  { return t.live }
func toneWait(t tuiTheme) lipgloss.Style  { return t.warn }
func toneInfo(t tuiTheme) lipgloss.Style  { return t.info }
func toneOK(t tuiTheme) lipgloss.Style    { return t.ok }
func toneBad(t tuiTheme) lipgloss.Style   { return t.bad }
func toneMuted(t tuiTheme) lipgloss.Style { return t.muted }

var tuiFlightChips = map[string]tuiChip{
	"dispatched": {"○", "o", toneInfo},
	"flying":     {"▶", ">", toneLive},
	"asking":     {"?", "?", toneWait},
	"review":     {"◐", "~", toneInfo},
	"holding":    {"‖", "=", toneWait},
	"takeoff":    {"✓", "+", toneOK},
	"outside":    {"↗", "^", toneMuted},
	"grounded":   {"■", "x", toneMuted},
	"reported":   {"✓", "+", toneOK},
	"pushed":     {"↑", "^", toneOK},
}

var tuiRunChips = map[string]tuiChip{
	"queued":      {"○", "o", toneInfo},
	"leased":      {"▶", ">", toneLive},
	"done":        {"✓", "+", toneOK},
	"failed":      {"✗", "x", toneBad},
	"stopped":     {"■", "-", toneMuted},
	"lost":        {"◌", "%", toneBad},
	"needs_owner": {"!", "!", toneWait},
	"handoff":     {"↷", "~", toneInfo},
}

var tuiDecisionChips = map[string]tuiChip{
	"open":       {"●", "*", toneWait},
	"answered":   {"✓", "+", toneOK},
	"superseded": {"↷", "~", toneMuted},
	"archived":   {"■", "-", toneMuted},
}

// render draws the chip for word; a state this binary does not know keeps its word, escaped.
func (t tuiTheme) render(c tuiChip, word string) string {
	if c.tone == nil {
		c = tuiChip{"·", ".", toneMuted}
	}
	glyph := c.glyph
	if t.ascii {
		glyph = c.ascii
	}
	return c.tone(t).Render(glyph + " " + escaped(word))
}

// flightChip is a flight's state; an empty one is a flight the Tower does not fly.
func (t tuiTheme) flightChip(state string) string {
	if state == "" {
		return t.render(tuiChip{}, "not flown")
	}
	return t.render(tuiFlightChips[state], state)
}

// runChip is a run's state, marked as asking while its Pilot waits on an answer.
func (t tuiTheme) runChip(r api.RunInfo) string {
	if r.Asking {
		return t.render(tuiFlightChips["asking"], r.State+", asking")
	}
	return t.render(tuiRunChips[r.State], r.State)
}

// decisionChip is a decision's lifecycle; the ones the dashboard lists wait, so none is open.
func (t tuiTheme) decisionChip(lifecycle string) string {
	if lifecycle == "" {
		lifecycle = "open"
	}
	return t.render(tuiDecisionChips[lifecycle], lifecycle)
}

// pad fills s with spaces to n columns, measured as the terminal shows it.
func pad(s string, n int) string {
	return s + strings.Repeat(" ", max(n-lipgloss.Width(s), 0))
}
