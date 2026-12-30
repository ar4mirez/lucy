package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/decision"
)

// What the detail pane shows of the selected flight, decision or event: only what the refresh
// already read. Everything a run, forge or config wrote is escaped before it is styled.

// paneTitle names the detail pane after what it shows.
func (m *tuiModel) paneTitle() string {
	switch m.tabName() {
	case "flights":
		return "Flight"
	case "runs":
		if r, ok := m.selectedRun(); ok && tuiLive(r) {
			return "Live"
		}
		return "Run"
	case "resources":
		return "Resource policy"
	case "events":
		return "Event"
	}
	if d, ok := m.selectedDecision(); ok {
		switch d.Kind {
		case decision.KindMerge:
			return "Merge"
		case decision.KindQuestion:
			return "Question"
		}
	}
	return "Decision"
}

// listTitle names the list pane.
func (m *tuiModel) listTitle() string {
	switch m.tabName() {
	case "flights":
		return "Flights"
	case "runs":
		return "Runs"
	case "decisions":
		return "Waiting on you"
	case "resources":
		return "Limits and dispatch decisions"
	}
	return "Events" + m.theme.separator() + "latest 20"
}

// itemKey identifies the item under the cursor across refreshes, or is empty when there is none.
func (m *tuiModel) itemKey(i int) string {
	if i < 0 || i >= m.rows() {
		return ""
	}
	switch m.tabName() {
	case "flights":
		f := m.snap.flights.Flights[i]
		return f.Org + "/" + f.Name
	case "decisions":
		return m.snap.decisions.Decisions[i].ID
	case "resources":
		return fmt.Sprintf("resource-%d", i)
	case "events":
		return strconv.FormatInt(m.event(i).Seq, 10)
	}
	return ""
}

// event is the i-th event as the list shows them, newest first.
func (m *tuiModel) event(i int) api.EventInfo {
	return m.snap.events.Events[len(m.snap.events.Events)-1-i]
}

// detailPane is the selected item's detail, wrapped to width columns.
func (m *tuiModel) detailPane(width int) []string {
	if m.cursor >= m.rows() {
		return nil
	}
	p := &tuiPaneText{m: m, width: max(width, 1)}
	switch m.tabName() {
	case "flights":
		p.flight(m.snap.flights.Flights[m.cursor])
	case "decisions":
		p.decision(m.snap.decisions.Decisions[m.cursor])
	case "resources":
		p.resources(m.cursor)
	case "events":
		p.event(m.event(m.cursor))
	}
	return p.lines
}

// tuiPaneText collects a pane's lines.
type tuiPaneText struct {
	m     *tuiModel
	width int
	lines []string
}

// add appends s, already escaped, wrapped.
func (p *tuiPaneText) add(s string) { p.lines = append(p.lines, prose(s, p.width)...) }

// gap appends an empty line between two parts.
func (p *tuiPaneText) gap() {
	if n := len(p.lines); n > 0 && p.lines[n-1] != "" {
		p.lines = append(p.lines, "")
	}
}

// field appends a named value, already escaped, or nothing when the value is empty.
func (p *tuiPaneText) field(name, value string) {
	if value == "" {
		return
	}
	for i, l := range prose(value, p.width-9) {
		label := ""
		if i == 0 {
			label = name
		}
		p.lines = append(p.lines, p.m.theme.dim.Render(pad(label, 8))+" "+l)
	}
}

// text appends untrusted text, line by line.
func (p *tuiPaneText) text(s string) {
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		p.add(tuiText(strings.TrimSuffix(l, "\r")))
	}
}

func (p *tuiPaneText) flight(f api.FlightInfo) {
	t := p.m.theme
	p.add(t.title.Render(untrusted(f.Org+"/"+f.Name)) + "  " + t.flightChip(f.State))
	if f.Goal != "" {
		p.add(tuiText(f.Goal))
	}
	p.gap()
	p.lines = append(p.lines, p.m.track(f, p.width)...)
	p.gap()
	for _, w := range []string{f.Waiting, f.StepError} {
		if w != "" {
			p.add(t.warn.Render(tuiText(w)))
		}
	}
	if !f.RetryAt.IsZero() {
		p.field("retry", f.RetryAt.Local().Format("15:04:05"))
	}
	p.field("reason", tuiText(f.Reason))
	p.field("runway", untrusted(f.Runway))
	p.field("shape", untrusted(f.Shape))
	p.field("class", untrusted(f.Class))
	p.field("posture", untrusted(f.Autonomy))
	if f.Adopted > 0 {
		p.field("adopted", fmt.Sprintf("PR #%d", f.Adopted))
	}
	ready := condText(f.Ready)
	if f.Ready.Status != "True" && f.Ready.Message != "" {
		ready += ": " + tuiText(f.Ready.Message)
	}
	p.field("ready", ready)
	if f.Dispatched.Status == "False" && f.Dispatched.Message != "" {
		p.field("dispatch", tuiText(f.Dispatched.Message))
	}
	p.field("runs", strconv.Itoa(f.Runs))
	p.field("cost", tuiCost(f.CostMicros))
	if f.Tokens.Input > 0 || f.Tokens.Output > 0 {
		p.field("tokens", fmt.Sprintf("%d in%s%d out", f.Tokens.Input, t.separator(), f.Tokens.Output))
	}
	p.latestRun(f)
	if f.Report != "" {
		p.gap()
		p.add(t.dim.Render("report"))
		p.text(f.Report)
	}
}

// latestRun is the flight's newest run, from the runs read, or from what the flight says of it.
func (p *tuiPaneText) latestRun(f api.FlightInfo) {
	if f.LatestRun == "" {
		return
	}
	p.gap()
	p.add(p.m.theme.dim.Render("latest run"))
	if f.Routing.Reason != "" {
		p.field("Pilot", untrusted(f.Routing.String()))
	}
	for _, r := range p.m.snap.runs {
		if r.Org == f.Org && r.Org+"/"+r.Run == f.LatestRun {
			line := untrusted(r.Run) + "  " + p.m.runChip(r)
			if r.Placement != "" {
				line += "  " + untrusted(r.Placement)
			}
			p.add(line)
			if r.PR > 0 {
				p.field("pull", fmt.Sprintf("PR #%d", r.PR))
			}
			p.field("why", tuiText(r.Reason))
			return
		}
	}
	p.add(untrusted(f.LatestRun) + "  " + untrusted(f.RunState))
}

func (p *tuiPaneText) decision(d api.CatalogDecision) {
	m, t := p.m, p.m.theme
	p.add(t.title.Render(untrusted(d.ID)) + "  " + t.decisionChip(d.Lifecycle) + "  " + untrusted(d.Kind))
	p.field("scope", untrusted(d.Scope))
	if !d.Opened.IsZero() {
		p.field("opened", d.Opened.Local().Format("2006-01-02 15:04"))
	}
	p.gap()
	p.add(tuiText(d.Summary))
	if d.Body != "" {
		p.gap()
		p.text(d.Body)
	}
	if d.Proposed != "" {
		p.gap()
		cut := ""
		if d.ProposalTruncated {
			cut = " (cut short)"
		}
		p.add(t.dim.Render("suggested by " + untrusted(d.ProposedBy) + cut))
		p.text(d.Proposed)
	}
	if f, ok := m.findFlight(d.Org, d.Subject); ok {
		p.gap()
		p.add(untrusted(f.Org+"/"+f.Name) + "  " + t.flightChip(f.State))
		p.lines = append(p.lines, m.track(f, p.width)...)
		p.field("cost", tuiCost(f.CostMicros))
		p.latestRun(f)
	}
	if d.Waiting != "" {
		p.gap()
		p.add(t.dim.Render("waiting on lucy"))
		p.text(d.Waiting)
	}
	p.gap()
	if _, refusal := decideTarget(d); refusal != "" {
		p.add(t.dim.Render(untrusted(refusal)))
		return
	}
	switch d.Kind {
	case decision.KindMerge:
		p.add(t.key.Render("a") + " approves it, as lucy approve does")
	default:
		p.add(t.key.Render("a") + " answers it with an offered option, as lucy answer does")
	}
}

func (p *tuiPaneText) event(e api.EventInfo) {
	t := p.m.theme
	p.add(t.title.Render(fmt.Sprintf("%d %s", e.Seq, untrusted(e.Type))))
	p.field("time", e.Time.Local().Format("2006-01-02 15:04:05"))
	p.field("actor", untrusted(e.Actor))
	p.field("stream", fmt.Sprintf("%s (%d)", untrusted(e.Stream), e.StreamVersion))
	p.gap()
	var fields map[string]json.RawMessage
	if json.Unmarshal(e.Payload, &fields) != nil {
		p.add(escaped(string(e.Payload)))
		return
	}
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		var s string
		if json.Unmarshal(fields[k], &s) != nil {
			var b bytes.Buffer
			if json.Compact(&b, fields[k]) != nil {
				continue
			}
			s = b.String()
		}
		p.add(t.dim.Render(escaped(k)))
		for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
			for _, w := range prose(escaped(strings.ReplaceAll(strings.TrimSuffix(l, "\r"), "\t", "    ")), p.width-2) {
				p.lines = append(p.lines, "  "+w)
			}
		}
	}
}

// decideBox is what the box of an approval or an answer says: the context, which may be shortened,
// and what is asked, which may not. The question and its options are the Pilot's: escaped.
func (m *tuiModel) decideBox(act tuiDecide, width int) (title string, context, ask []string) {
	if act.kind == decision.KindMerge {
		for _, d := range m.snap.decisions.Decisions {
			if d.ID == act.id && d.Summary != "" {
				context = prose(tuiText(d.Summary), width)
			}
		}
		return "Merge", context, m.askLines("approve the merge of "+untrusted(act.name())+" ("+act.id+")?  y/n", width)
	}
	for _, line := range strings.Split(act.body, "\n") {
		context = append(context, prose(tuiText(line), width)...)
	}
	if act.answer != "" {
		return "Question", context, m.askLines("answer "+untrusted(act.name())+" with "+tuiText(act.answer)+"?  y/n", width)
	}
	for i, c := range act.choices {
		ask = append(ask, prose(fmt.Sprintf("[%d] %s", i+1, tuiText(c)), width)...)
	}
	for _, k := range m.confirmKeys() {
		ask = append(ask, m.cut(m.theme.key.Render(k.Help().Key)+" "+m.theme.dim.Render(k.Help().Desc), width))
	}
	return "Question", context, ask
}

// askLines is the line that asks, wrapped and styled.
func (m *tuiModel) askLines(s string, width int) []string {
	out := prose(s, width)
	for i := range out {
		out[i] = m.theme.warn.Render(out[i])
	}
	return out
}
