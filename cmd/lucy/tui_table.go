package main

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The lists are tables that fit the terminal: a column names the narrowest terminal that shows it,
// so columns drop by priority as the width shrinks. Cells are escaped and styled by their view;
// widths are measured as the terminal shows them.

// The width classes: every column shows from tuiWide up, fewer from tuiMedium, and under it a row's
// name, its state and one more.
const (
	tuiMedium = 60
	tuiWide   = 100
)

// tuiColumn is one column. A fit column is as wide as its widest cell, up to width, and gives way
// when the row does not fit; a flex column takes what is left; any other is width wide.
type tuiColumn struct {
	title     string
	width     int
	from      int // the narrowest terminal that shows it
	fit, flex bool
}

// tuiMinColumn is the narrowest a fit column is squeezed to.
const tuiMinColumn = 8

// tuiTable lays rows out under cols for a terminal width columns wide, avail of them for a row.
// Each row has a cell for every column, shown or not.
func (m *tuiModel) tuiTable(cols []tuiColumn, rows [][]string, width, avail int) (head string, lines []string) {
	var shown []int
	for i, c := range cols {
		if width >= c.from {
			shown = append(shown, i)
		}
	}
	w := make([]int, len(cols))
	used, flex := len(shown)-1, -1 // a space between columns
	for _, i := range shown {
		c := cols[i]
		switch {
		case c.flex:
			// The fit columns give way until the flex one has room for its title.
			flex = i
			used += lipgloss.Width(c.title)
			continue
		case c.fit:
			w[i] = lipgloss.Width(c.title)
			for _, r := range rows {
				w[i] = max(w[i], lipgloss.Width(r[i]))
			}
			w[i] = min(w[i], c.width)
		default:
			w[i] = c.width
		}
		used += w[i]
	}
	for used > avail {
		widest := -1
		for _, i := range shown {
			if cols[i].fit && w[i] > tuiMinColumn && (widest < 0 || w[i] > w[widest]) {
				widest = i
			}
		}
		if widest < 0 {
			break
		}
		w[widest]--
		used--
	}
	if flex >= 0 {
		w[flex] = max(avail-used+lipgloss.Width(cols[flex].title), 0)
	}
	line := func(cell func(int) string) string {
		var parts []string
		for _, i := range shown {
			parts = append(parts, pad(m.cut(cell(i), w[i]), w[i]))
		}
		return ansi.Truncate(strings.TrimRight(strings.Join(parts, " "), " "), max(avail, 0), m.theme.ellipsis())
	}
	head = line(func(i int) string { return cols[i].title })
	for _, r := range rows {
		lines = append(lines, line(func(i int) string { return r[i] }))
	}
	return head, lines
}

// table is the current view's column titles and one line per row, for the whole terminal or, in two
// panes, the list's.
func (m *tuiModel) table() (string, []string) {
	var cols []tuiColumn
	var rows [][]string
	switch m.tabName() {
	case "flights":
		cols = []tuiColumn{{title: "FLIGHT", width: 28, fit: true}, {title: "STATE", width: 12},
			{title: "READY", width: 7, from: tuiMedium}, {title: "RUNWAY", width: 10, from: tuiWide, fit: true},
			{title: "POSTURE", width: 7, from: tuiWide}, {title: "RUNS", width: 4, from: tuiMedium},
			{title: "COST", width: 7}, {title: "GOAL", from: tuiWide, flex: true}}
		for _, f := range m.snap.flights.Flights {
			goal := tuiText(f.Goal)
			switch {
			case strings.HasPrefix(f.Waiting, "resource policy"):
				goal = "[deferred] " + goal
			case f.Waiting != "":
				goal = "[waiting: no runner] " + goal
			}
			rows = append(rows, []string{untrusted(f.Org + "/" + f.Name), m.theme.flightChip(f.State), condText(f.Ready),
				untrusted(f.Runway), untrusted(f.Autonomy), fmt.Sprint(f.Runs), tuiCost(f.CostMicros), goal})
		}
	case "runs":
		cols = []tuiColumn{{title: "RUN", width: 28, fit: true}, {title: "STATE", width: 16},
			{title: "WHERE", width: 9, from: tuiMedium}, {title: "LAST", width: 8}, {title: "RESULT", from: tuiMedium, flex: true}}
		for _, r := range m.runsNewestFirst() {
			extra := r.Reason
			if r.PR > 0 {
				extra = fmt.Sprintf("PR #%d", r.PR)
			}
			rows = append(rows, []string{untrusted(r.Org + "/" + r.Run), m.runChip(r), untrusted(r.Placement),
				r.Activity.Local().Format("15:04:05"), tuiText(extra)})
		}
	case "decisions":
		cols = []tuiColumn{{title: "ID", width: 12, fit: true}, {title: "STATE", width: 12},
			{title: "KIND", width: 9, from: tuiWide}, {title: "SCOPE", width: 28, fit: true},
			{title: "SUMMARY", from: tuiMedium, flex: true}}
		for _, d := range m.snap.decisions.Decisions {
			rows = append(rows, []string{untrusted(d.ID), m.theme.decisionChip(d.Lifecycle), untrusted(d.Kind),
				untrusted(d.Scope), tuiText(d.Summary)})
		}
	case "resources":
		cols = []tuiColumn{{title: "SCOPE / RUN", width: 28, fit: true}, {title: "RESOURCE STATUS", flex: true}}
		r := m.snap.status.Resources
		rows = append(rows, []string{"Machine", fmt.Sprintf("%d leased / %d", r.MachineLeased, r.MachineConcurrency)})
		for _, scope := range r.Scopes {
			rows = append(rows, []string{untrusted(resourceScope(scope.Org, scope.Project)),
				fmt.Sprintf("%d leased, %d queued", scope.Leased, scope.Queued)})
		}
		for _, d := range r.Decisions {
			label := resourceScope(d.Org, d.Project)
			if d.Run != "" {
				label = d.Org + "/" + d.Run
			}
			rows = append(rows, []string{untrusted(label), untrusted(d.Summary())})
		}
	default:
		cols = []tuiColumn{{title: "SEQ", width: 6, from: tuiMedium}, {title: "TIME", width: 8},
			{title: "TYPE", width: 24, fit: true}, {title: "STREAM", flex: true},
			{title: "ACTOR", width: 16, from: tuiWide, fit: true}}
		evs := m.snap.events.Events
		for i := len(evs) - 1; i >= 0; i-- {
			e := evs[i]
			rows = append(rows, []string{fmt.Sprint(e.Seq), e.Time.Local().Format("15:04:05"), untrusted(e.Type),
				untrusted(e.Stream), untrusted(e.Actor)})
		}
	}
	if m.twoPanes() {
		return m.tuiTable(cols, rows, m.listWidth(), m.listWidth()-6)
	}
	return m.tuiTable(cols, rows, m.width, m.width-2)
}

// tuiCost is a flight's cost in US dollars, or a dash when its runs reported none.
func tuiCost(micros int64) string {
	if micros <= 0 {
		return "-"
	}
	return fmt.Sprintf("$%.2f", float64(micros)/1e6)
}
