package main

import (
	"fmt"
	"strconv"
	"strings"

	bkey "charm.land/bubbles/v2/key"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The panes: from tuiWide columns up, every view shows the list on the left and the selected item's
// detail on the right; under it they show one pane, and in the flights, decisions and events views
// enter opens the detail. A y/n or a picker is drawn in a box, whole or not at all: while it does not fit, y sends
// nothing.

// tuiBoxMin is the narrowest a box is drawn.
const tuiBoxMin = 16

// hasDetail is whether enter opens the current view's detail in one pane. In the runs view it opens
// the run instead.
func (m *tuiModel) hasDetail() bool { return tuiTabs[m.tab] != "runs" }

func (m *tuiModel) twoPanes() bool { return m.width >= tuiWide }

// paneOpen is whether one pane shows the opened item's detail in place of the list.
func (m *tuiModel) paneOpen() bool { return m.opened != "" && m.width < tuiWide && m.hasDetail() }

// listWidth is the left pane's columns: half, and more for the events, whose rows are longer.
func (m *tuiModel) listWidth() int {
	if tuiTabs[m.tab] == "events" {
		return m.width * 3 / 5
	}
	return m.width / 2
}

// box draws lines in a border with title in its top edge, width columns wide and height rows high, or
// as high as the lines when height is 0. Lines that do not fit the height are counted, not shown.
func (m *tuiModel) box(title string, lines []string, width, height int, border lipgloss.Style) []string {
	tl, tr, bl, br, h, v := "╭", "╮", "╰", "╯", "─", "│"
	if m.theme.ascii {
		tl, tr, bl, br, h, v = "+", "+", "+", "+", "-", "|"
	}
	inner := max(width-4, 0)
	if height > 0 {
		room := max(height-2, 0)
		if len(lines) > room && room > 0 {
			more := m.theme.dim.Render(fmt.Sprintf("%s %d more lines", m.theme.ellipsis(), len(lines)-room+1))
			lines = append(append([]string(nil), lines[:room-1]...), more)
		}
		lines = append([]string(nil), lines[:min(len(lines), room)]...)
		for len(lines) < room {
			lines = append(lines, "")
		}
	}
	head := m.cut(title, max(width-6, 1))
	out := []string{border.Render(tl+h+" ") + m.theme.title.Render(head) + " " +
		border.Render(strings.Repeat(h, max(width-lipgloss.Width(head)-5, 0))+tr)}
	for _, l := range lines {
		out = append(out, border.Render(v)+" "+pad(m.cut(l, inner), inner)+" "+border.Render(v))
	}
	return append(out, border.Render(bl+strings.Repeat(h, max(width-2, 0))+br))
}

// untab turns each tab into four spaces, before text is escaped, wrapped or measured.
func untab(s string) string { return strings.ReplaceAll(s, "\t", "    ") }

// tuiText is untrusted for the TUI's free text: a tab reads as space, not as an escape.
func tuiText(s string) string { return untrusted(untab(s)) }

// prose wraps s, already escaped, at spaces to n columns.
func prose(s string, n int) []string {
	return strings.Split(ansi.Wrap(s, max(n, 1), ""), "\n")
}

// confirming is whether a y/n or a picker is open.
func (m *tuiModel) confirming() bool { return m.confirm != nil || m.decide != nil }

// confirmBox is the open confirmation in a box width columns wide and at most height rows high, or
// exactly that high when it fills a pane. ok is
// false when it does not fit: what is asked is never cut, and only the question or the summary
// above it gives way, to a line that says where to read all of it.
func (m *tuiModel) confirmBox(width, height int, fill bool) (lines []string, ok bool) {
	inner := width - 4
	if width < tuiBoxMin {
		return nil, false
	}
	title, border := "cancel", m.theme.bad
	var context, ask []string
	var more string
	if m.confirm != nil {
		ask = prose(untrusted(m.confirm.prompt()), inner)
	} else {
		act := *m.decide
		border = m.theme.warn
		title, context, ask = m.decideBox(act, inner)
		more = "lucy questions shows it all"
		if len(context) > 0 {
			ask = append([]string{""}, ask...)
		}
		if act.kind != "question" {
			more = "lucy decisions shows it all"
		}
	}
	room := height - 2 - len(ask)
	if room < 0 || (len(context) > 0 && room == 0) {
		return nil, false
	}
	if len(context) > room {
		context = append(context[:room-1], m.cut(m.theme.ellipsis()+" ("+more+")", inner))
	}
	high := 0
	if fill {
		high = height
	}
	return m.box(title, append(context, ask...), width, high, border), true
}

// overlay puts box in the middle of the frame, dimming the frame behind it; the footer, the last
// line, stays as it is.
func (m *tuiModel) overlay(frame, box []string) []string {
	out := make([]string, m.height)
	copy(out, frame)
	for i := range out {
		if i < len(frame)-1 {
			out[i] = m.theme.dim.Render(ansi.Strip(out[i]))
		}
	}
	w := lipgloss.Width(box[0])
	x, y := max((m.width-w)/2, 0), max((m.height-len(box))/2, 0)
	for i, l := range box {
		under := ansi.Strip(out[y+i])
		left := pad(ansi.Truncate(under, x, ""), x)
		right := ansi.TruncateLeft(under, x+w, "")
		if right != "" {
			right = m.theme.dim.Render(right)
		}
		out[y+i] = ansi.Truncate(m.theme.dim.Render(left)+l+right, m.width, "")
	}
	return out
}

// tooSmall is what shows when the open confirmation does not fit the terminal.
func (m *tuiModel) tooSmall() string {
	lines := prose("too small to show the whole question: enlarge the terminal. Nothing is sent; n or esc drops it", m.width)
	for i, l := range lines {
		lines[i] = m.theme.warn.Render(l)
	}
	return strings.Join(lines[:min(len(lines), max(m.height, 1))], "\n")
}

// confirmKeys is the footer while a confirmation is open.
func (m *tuiModel) confirmKeys() []bkey.Binding {
	k := m.keys
	switch {
	case m.confirm != nil:
		return []bkey.Binding{k.CancelYes, k.CancelNo}
	case m.decide.confirming():
		return []bkey.Binding{k.SendYes, described(k.SendNo, "n/q/esc", "send nothing")}
	}
	return []bkey.Binding{described(k.Pick, "1-"+strconv.Itoa(len(m.decide.choices)), "pick"), k.Drop}
}
