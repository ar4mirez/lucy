package main

import (
	"fmt"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
)

// The header names the program and both versions, counts what waits on the owner and what is live,
// and counts each org's flights and runs; the tab bar under it names the views.

// header is the first line: the brand on the left, what needs the owner on the right. view names
// the current view when there is no tab bar to show it.
func (m *tuiModel) header(view string) string {
	daemon := untrusted(m.snap.status.ServerVersion)
	left := m.theme.brand()
	if m.width >= tuiMedium {
		version := " tui " + untrusted(m.version)
		if daemon != "" {
			version += " (daemon " + daemon + ")"
		}
		left += m.theme.dim.Render(version)
	}
	if view != "" {
		left += "  " + m.theme.title.Render(view)
	}
	live := 0
	for _, n := range m.snap.live {
		live += n
	}
	needs := m.theme.dim
	if len(m.snap.decisions.Decisions) > 0 {
		needs = m.theme.warn
	}
	dot, plane := "●", "▶"
	if m.theme.ascii {
		dot, plane = "*", ">"
	}
	right := needs.Render(fmt.Sprintf("%s %d need you", dot, len(m.snap.decisions.Decisions))) + "  " +
		m.theme.info.Render(fmt.Sprintf("%s %d live", plane, live))
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right)
	return m.cut(left+strings.Repeat(" ", max(gap, 2))+right, m.width)
}

// orgsLine counts each org's flights and live runs, or is empty when there are none.
func (m *tuiModel) orgsLine() string {
	flights, live := map[string]int{}, m.snap.live
	for _, f := range m.snap.flights.Flights {
		flights[f.Org]++
	}
	var orgs []string
	for o := range flights {
		orgs = append(orgs, o)
	}
	for o := range live {
		if _, ok := flights[o]; !ok {
			orgs = append(orgs, o)
		}
	}
	sort.Strings(orgs)
	var parts []string
	for _, o := range orgs {
		parts = append(parts, fmt.Sprintf("%s: %d flights, %d live runs", untrusted(o), flights[o], live[o]))
	}
	return strings.Join(parts, m.theme.separator())
}

// warnings are the lines that say something is wrong: versions that differ, an org with no runner,
// a daemon that cannot be read.
func (m *tuiModel) warnings() []string {
	var out []string
	if daemon := m.snap.status.ServerVersion; daemon != "" && daemon != m.version {
		out = append(out, m.theme.warn.Render(m.cut(fmt.Sprintf("version mismatch: this is %s, the daemon is %s. Quit, check PATH with lucy --version, start lucy tui again",
			untrusted(m.version), untrusted(daemon)), m.width)))
	}
	noRunner := map[string]bool{}
	for _, f := range m.snap.flights.Flights {
		if f.Waiting != "" && !strings.HasPrefix(f.Waiting, "resource policy") && !noRunner[f.Org] {
			noRunner[f.Org] = true
			out = append(out, m.styled(m.theme.warn, fmt.Sprintf("%s: no runner is connected, start one with lucy runner --org %s",
				untrusted(f.Org), untrusted(f.Org)))...)
		}
	}
	if m.snap.err != nil {
		out = append(out, m.styled(m.theme.bad, "cannot read the daemon: "+untrusted(m.snap.err.Error()))...)
	}
	return out
}

// styled wraps s, already escaped, to the terminal's width and styles each line.
func (m *tuiModel) styled(style lipgloss.Style, s string) []string {
	var out []string
	for _, l := range wrap(s, max(m.width, 20)) {
		out = append(out, style.Render(l))
	}
	return out
}

// tabBar names the views, each with the key that opens it and what it holds. When they do not fit,
// the views not shown keep only their key.
func (m *tuiModel) tabBar() string {
	bar := func(pad string, short bool) string {
		var parts []string
		for i, t := range m.tabs() {
			label := fmt.Sprintf("[%d] %s%s", i+1, t, m.tabCount(t))
			if short && i != m.tab {
				label = fmt.Sprintf("[%d]", i+1)
			}
			label = pad + label + pad
			if i == m.tab {
				label = m.theme.active.Render(label)
			} else {
				label = m.theme.muted.Render(label)
			}
			parts = append(parts, label)
		}
		if pad == "" {
			return strings.Join(parts, " ")
		}
		return strings.Join(parts, "")
	}
	for _, s := range []string{bar(" ", false), bar("", false), bar("", true)} {
		if lipgloss.Width(s) <= m.width {
			return s
		}
	}
	return m.cut(bar("", true), m.width)
}
