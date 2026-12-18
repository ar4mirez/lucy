package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

// The runs view's right pane, from tuiWide columns: what is known of the selected run and, for a
// live one, a read-only preview of its session. The preview follows one run, the selected live one,
// and only once the cursor has rested on it: attach.read, a query, is never called for another run,
// and the two-second refresh does not call it. Enter still hands the terminal to lucy attach.

const (
	// tuiRest is how long the cursor stays on a live run before its session is read.
	tuiRest = 400 * time.Millisecond
	// tuiPreviewPause is how long the preview waits to read again once it has caught up.
	tuiPreviewPause = 500 * time.Millisecond
	// tuiPreviewPage is the most events attach.read answers at once: a full page means more wait.
	tuiPreviewPage = 100
	// tuiPreviewKeep is how many of the run's latest events the preview keeps.
	tuiPreviewKeep = 200
)

// tuiPreview is the preview of one live run. seq names the choice of run: a message of an earlier
// one is dropped, so moving away and back rests again.
type tuiPreview struct {
	seq    int
	run    string // the run followed or rested on, or empty for none
	ctx    context.Context
	cancel context.CancelFunc // ends the read in flight
	read   bool               // whether a page has arrived
	page   api.AttachPage     // the latest page, without its events
	events []api.AttachEvent  // the latest events, oldest first
	err    error
}

type tuiRested struct{ seq int }
type tuiPreviewMore struct{ seq int }
type tuiPreviewRead struct {
	seq  int
	page api.AttachPage
	err  error
}

// previewTarget is the run the preview should show: the selected live run while its pane is on the
// screen, or none.
func (m *tuiModel) previewTarget() string {
	if m.help || m.detail != nil || !m.twoPanes() {
		return ""
	}
	if r, ok := m.selectedRun(); ok && tuiLive(r) {
		return r.Org + "/" + r.Run
	}
	return ""
}

// syncPreview drops the preview of a run that is no longer the target, and starts the rest of the
// new one.
func (m *tuiModel) syncPreview() tea.Cmd {
	target := m.previewTarget()
	if target == m.preview.run {
		return nil
	}
	m.stopPreview()
	if target == "" {
		return nil
	}
	m.preview.run = target
	seq := m.preview.seq
	return tea.Tick(tuiRest, func(time.Time) tea.Msg { return tuiRested{seq} })
}

// stopPreview forgets the preview and ends its read.
func (m *tuiModel) stopPreview() {
	if m.preview.cancel != nil {
		m.preview.cancel()
	}
	m.preview = tuiPreview{seq: m.preview.seq + 1}
}

// readPreview reads the previewed run's session after what it has, waiting for something new as
// lucy attach does.
func (m *tuiModel) readPreview() tea.Cmd {
	if m.preview.ctx == nil {
		m.preview.ctx, m.preview.cancel = context.WithCancel(context.Background())
	}
	c, parent, seq := m.c, m.preview.ctx, m.preview.seq
	params := api.AttachParams{Run: m.preview.run, AfterSeq: m.preview.page.Next, WaitMS: int(attachWait / time.Millisecond)}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, attachWait+client.DefaultTimeout)
		defer cancel()
		var page api.AttachPage
		err := c.Call(ctx, api.MethodAttach, params, &page)
		return tuiPreviewRead{seq: seq, page: page, err: err}
	}
}

// tookPreview keeps a page and asks for the next one: at once while the run's backlog lasts, after a
// pause once caught up, and not at all after the run ended or a read failed.
func (m *tuiModel) tookPreview(msg tuiPreviewRead) tea.Cmd {
	if msg.seq != m.preview.seq {
		return nil
	}
	if msg.err != nil {
		m.preview.err = msg.err
		return nil
	}
	p := &m.preview
	p.read, p.page = true, msg.page
	p.page.Events = nil
	p.events = append(p.events, msg.page.Events...)
	p.events = p.events[max(len(p.events)-tuiPreviewKeep, 0):]
	switch {
	case msg.page.Final:
		return nil
	case len(msg.page.Events) >= tuiPreviewPage:
		return m.readPreview()
	}
	seq := p.seq
	return tea.Tick(tuiPreviewPause, func(time.Time) tea.Msg { return tuiPreviewMore{seq} })
}

// runPane is the selected run's pane, width columns wide and at most height lines.
func (m *tuiModel) runPane(width, height int) []string {
	r, ok := m.selectedRun()
	if !ok {
		return nil
	}
	width = max(width, 1)
	t := m.theme
	p := &tuiPaneText{m: m, width: width}
	head := t.title.Render(untrusted(r.Org+"/"+r.Run)) + "  " + t.runChip(r)
	if r.Placement != "" {
		head += "  " + untrusted(r.Placement)
	}
	p.add(head)
	m.runFields(p, r)
	if !tuiLive(r) {
		p.gap()
		p.add(t.dim.Render("enter shows what it stored"))
		return p.lines
	}
	p.lines = append(p.lines, t.rule(width))
	foot := []string{
		m.cut(t.dim.Render("live preview, view-only"), width),
		m.cut(t.key.Render("enter")+" "+t.dim.Render("takes over the whole terminal"), width),
	}
	// The session's latest lines fill what is left, over the two that say what this is.
	room := max(height-len(p.lines)-len(foot)-1, 1)
	tail := m.previewLines(r.Org+"/"+r.Run, width, room)
	p.lines = append(p.lines, tail...)
	for range room - len(tail) {
		p.lines = append(p.lines, "")
	}
	return append(append(p.lines, ""), foot...)
}

// runFields is what the refresh read of a run.
func (m *tuiModel) runFields(p *tuiPaneText, r api.RunInfo) {
	if r.Flight != "" {
		p.field("flight", untrusted(r.Org+"/"+r.Flight))
	}
	if !r.Activity.IsZero() {
		p.field("last", r.Activity.Local().Format("15:04:05"))
	}
	if r.PR > 0 {
		p.field("pull", fmt.Sprintf("PR #%d", r.PR))
	}
	p.field("why", untrusted(r.Reason))
	if r.Tokens.Input > 0 || r.Tokens.Output > 0 {
		p.field("tokens", fmt.Sprintf("%d in%s%d out", r.Tokens.Input, m.theme.separator(), r.Tokens.Output))
	}
	if r.CostMicros > 0 {
		p.field("cost", tuiCost(r.CostMicros))
	}
}

// previewLines is the last room lines of the previewed session of run. What the run streamed is
// untrusted: escaped, line by line, before it is styled.
func (m *tuiModel) previewLines(run string, width, room int) []string {
	t, pv := m.theme, m.preview
	note := func(s string) []string {
		out := prose(s, width)
		for i := range out {
			out[i] = t.dim.Render(out[i])
		}
		return out[:min(len(out), room)]
	}
	switch {
	case pv.run != run || (!pv.read && pv.err == nil):
		return note("reading" + t.ellipsis())
	case pv.err != nil:
		return note("cannot read the session (r tries again): " + untrusted(pv.err.Error()))
	}
	var foot []string
	if pv.page.Asking {
		for _, l := range prose("asking: "+untrusted(pv.page.Question), width) {
			foot = append(foot, t.warn.Render(l))
		}
	}
	if pv.page.Final {
		foot = append(foot, note("ended: "+escaped(pv.page.State))...)
	}
	foot = foot[:min(len(foot), room)]
	var out []string
	for i := len(pv.events) - 1; i >= 0 && len(out) < room-len(foot); i-- {
		out = append(previewEvent(t, pv.events[i], width), out...)
	}
	out = append(out[max(len(out)-(room-len(foot)), 0):], foot...)
	if len(out) == 0 {
		return note("nothing streamed yet")
	}
	return out
}

// previewEvent is one streamed event: its time, kind and text, the text's further lines indented.
func previewEvent(t tuiTheme, e api.AttachEvent, width int) []string {
	head := e.Time.Local().Format("15:04:05") + " " + escaped(e.Kind)
	var out []string
	for i, line := range strings.Split(strings.TrimRight(e.Text, "\n"), "\n") {
		line = escaped(strings.ReplaceAll(strings.TrimSuffix(line, "\r"), "\t", "    "))
		if i == 0 {
			line = head + " " + line
		} else {
			line = "    " + line
		}
		out = append(out, wrap(line, width)...)
	}
	if rest, ok := strings.CutPrefix(out[0], head); ok {
		out[0] = t.dim.Render(head) + rest
	}
	return out
}
