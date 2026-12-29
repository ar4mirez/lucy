package main

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/ar4mirez/lucy/internal/api"
)

// The flight path under the flights list: the selected flight's steps, and where its state puts it.
// It is drawn from the state alone, so it says nothing the state does not: a grounded flight's steps
// are all left open, since the state does not say where it stopped, and a merged flight's hold stays
// open, since it need not have held.

// trackSteps is the path a flight of this shape and state takes.
func trackSteps(shape, state string) []string {
	switch {
	case state == "pushed":
		return []string{"dispatch", "fly", "pushed"}
	case shape == "research" || state == "reported":
		return []string{"dispatch", "fly", "report"}
	case shape == "hold":
		return []string{"dispatch", "review", "hold", "takeoff"}
	}
	return []string{"dispatch", "fly", "review", "hold", "takeoff"}
}

// trackAt is the step a state puts a flight on, and whether the flight ended there. ok is false for
// a state that places it nowhere.
func trackAt(state string, steps []string) (at int, done, ok bool) {
	step := map[string]string{"dispatched": "dispatch", "flying": "fly", "asking": "fly", "review": "review", "holding": "hold"}[state]
	switch state {
	case "takeoff", "reported", "pushed":
		return len(steps) - 1, true, true
	}
	at = slices.Index(steps, step)
	return at, false, at >= 0
}

// trackNote is what the track cannot draw.
func trackNote(f api.FlightInfo, placed bool) string {
	var note string
	switch {
	case f.State == "":
		return "not flown by the Tower"
	case f.State == "grounded":
		note = "grounded: where on the path it stopped is not recorded"
	case f.State == "outside":
		note = "merged outside lucy, not by this path"
	case f.State == "asking":
		note = "asking: waits on your answer"
	case f.State == "holding":
		note = "holding: waits on your approval"
	case !placed:
		note = "state " + untrusted(f.State) + " is not on the path"
	case strings.HasPrefix(f.Waiting, "resource policy"):
		note = "deferred by the resource policy"
	case f.Waiting != "":
		note = "waiting: no runner"
	}
	if f.Reason != "" && (f.State == "grounded" || f.State == "holding") {
		note += " (" + tuiText(f.Reason) + ")"
	}
	return note
}

// track is the path of f, width columns wide: the steps as marks on a line with their names under
// them, or in words when the line does not fit, and then what it cannot draw.
func (m *tuiModel) track(f api.FlightInfo, width int) []string {
	var out []string
	steps := trackSteps(f.Shape, f.State)
	at, done, placed := trackAt(f.State, steps)
	if f.State != "" {
		out = m.trackLine(f.State, steps, at, done, placed, width)
	}
	if note := trackNote(f, placed); note != "" {
		out = append(out, m.theme.dim.Render(m.cut(note, width)))
	}
	return out
}

func (m *tuiModel) trackLine(state string, steps []string, at int, done, placed bool, width int) []string {
	const narrowest = 9 // one step's columns: the longest name, dispatch, and a space
	last := len(steps) - 1
	gap := min((width-len(steps[last]))/last, 14)
	if gap < narrowest {
		if !placed {
			return nil
		}
		return []string{m.cut(fmt.Sprintf("step %d of %d: %s", at+1, len(steps), steps[at]), width)}
	}
	passed, ahead, open, here, leg, rest := "●", "○", "○", "▶", "━", "┄"
	if m.theme.ascii {
		passed, ahead, open, here, leg, rest = "*", "o", "o", ">", "-", "."
	}
	if g, ok := tuiFlightChips[state]; ok && (state == "asking" || state == "holding") {
		here = g.glyph
		if m.theme.ascii {
			here = g.ascii
		}
	}
	var marks, names strings.Builder
	for i, s := range steps {
		mark, style := ahead, m.theme.muted
		switch {
		case !placed:
		case done && s == "hold":
			mark = open
		case done:
			mark, style = passed, m.theme.ok
		case i < at:
			mark, style = passed, m.theme.ok
		case i == at:
			mark, style = here, tuiFlightChips[state].tone(m.theme)
		}
		marks.WriteString(style.Render(mark))
		name := style.Render(s)
		if i < last {
			line, lineStyle := rest, m.theme.muted
			if placed && i < at {
				line, lineStyle = leg, m.theme.ok
			}
			marks.WriteString(lineStyle.Render(strings.Repeat(line, gap-1)))
			name += strings.Repeat(" ", gap-lipgloss.Width(s))
		}
		names.WriteString(name)
	}
	return []string{marks.String(), names.String()}
}

// trackStrip is the flights view's lines under the list: the selected flight, its goal and its path.
func (m *tuiModel) trackStrip() []string {
	fs := m.snap.flights.Flights
	if m.tabName() != "flights" || m.cursor >= len(fs) {
		return nil
	}
	f := fs[m.cursor]
	width := m.width - 2
	title := m.theme.title.Render(untrusted(f.Org+"/"+f.Name)) + "  " + m.theme.flightChip(f.State)
	if f.Goal != "" {
		title += "  " + tuiText(f.Goal)
	}
	out := []string{m.theme.rule(m.width), "  " + m.cut(title, width)}
	for _, l := range m.track(f, width) {
		out = append(out, "  "+l)
	}
	return out
}
