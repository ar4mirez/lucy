package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	bkey "charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

// The detail view is what enter opens on a finished run. lucy attach ends as soon as it has printed
// such a run, so handing the terminal to it only flashed the screen; the dashboard shows what the
// run stored itself instead. The stream is finished, so it is read once and nothing refreshes while
// the view is open.

// tuiDetail is the open detail view of one finished run.
type tuiDetail struct {
	run    api.RunInfo
	loaded bool
	events []api.EventInfo
	err    error
	lines  []string // events as shown, wrapped to the width
	top    int      // the first line shown
}

// tuiEvents is one read of a finished run's events. gen is the load that read it.
type tuiEvents struct {
	gen    int
	events []api.EventInfo
	err    error
}

func (d *tuiDetail) name() string { return d.run.Org + "/" + d.run.Run }

// loadDetail reads every event of the open run, the ones lucy events --run lists. It takes a new
// generation, which ends the dashboard's refresh loop until the view is left.
func (m *tuiModel) loadDetail() tea.Cmd {
	m.gen++
	c, gen, run := m.c, m.gen, m.detail.name()
	return func() tea.Msg {
		events, err := readRunEvents(c, run)
		return tuiEvents{gen: gen, events: events, err: err}
	}
}

func readRunEvents(c *client.Client, run string) ([]api.EventInfo, error) {
	var out []api.EventInfo
	var after int64
	for {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		page, err := c.Events(ctx, api.EventsParams{Run: run, AfterSeq: after, Limit: 500})
		cancel()
		if err != nil {
			return out, err
		}
		out = append(out, page.Events...)
		if !page.More {
			return out, nil
		}
		after = page.Next
	}
}

// detailRoom is how many lines of events fit between the title and the hint.
func (m *tuiModel) detailRoom() int { return max(m.height-4, 3) }

func (m *tuiModel) scrollDetail(to int) {
	m.detail.top = max(0, min(to, len(m.detail.lines)-m.detailRoom()))
}

// layoutDetail wraps the open run's events to the terminal's width.
func (m *tuiModel) layoutDetail() {
	m.detail.lines = eventLines(m.detail.events, max(m.width-2, 20))
	m.scrollDetail(m.detail.top)
}

func (m *tuiModel) detailKey(k tea.KeyPressMsg) tea.Cmd {
	page, keys := m.detailRoom(), m.keys
	switch {
	case bkey.Matches(k, keys.Interrupt):
		return tea.Quit
	case bkey.Matches(k, keys.Back):
		m.detail = nil
		return m.load()
	case bkey.Matches(k, keys.Help):
		m.help, m.helpTop = true, 0
	case bkey.Matches(k, keys.Refresh):
		return m.loadDetail()
	case bkey.Matches(k, keys.Down):
		m.scrollDetail(m.detail.top + 1)
	case bkey.Matches(k, keys.Up):
		m.scrollDetail(m.detail.top - 1)
	case bkey.Matches(k, keys.PageDown):
		m.scrollDetail(m.detail.top + page)
	case bkey.Matches(k, keys.PageUp):
		m.scrollDetail(m.detail.top - page)
	case bkey.Matches(k, keys.Top):
		m.scrollDetail(0)
	case bkey.Matches(k, keys.Bottom):
		m.scrollDetail(len(m.detail.lines))
	}
	return nil
}

// eventLines is each event as one head line, then what it reported, indented, one line per line of
// its text, wrapped. What the run wrote is untrusted and escaped.
func eventLines(events []api.EventInfo, width int) []string {
	var out []string
	for _, e := range events {
		var p struct {
			Kind    string `json:"kind"`
			Text    string `json:"text"`
			Hook    string `json:"hook"`
			Outcome string `json:"outcome"`
			Need    string `json:"need"`
			Reason  string `json:"reason"`
			Tokens  struct {
				Input  int64 `json:"input"`
				Output int64 `json:"output"`
			} `json:"tokens"`
		}
		_ = json.Unmarshal(e.Payload, &p) // a payload that does not decode shows its head line only
		head := fmt.Sprintf("%s %d %s %s", e.Time.Local().Format("15:04:05"), e.Seq, e.Type, e.Actor)
		if p.Kind != "" {
			head += " [" + p.Kind + "]"
		}
		out = append(out, wrap(escaped(head), width)...)
		text := p.Text
		switch {
		case p.Kind == "hook":
			text = p.Hook
		case p.Kind == "usage":
			text = fmt.Sprintf("%d input, %d output tokens", p.Tokens.Input, p.Tokens.Output)
		case text == "":
			// The outcome of a run that ended, with its need and reason.
			if k, t := runEventSummary(e); k != "" || t != "" {
				text = strings.TrimSuffix(k+": "+t, ": ")
			}
		}
		if text == "" {
			continue
		}
		for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
			line = strings.ReplaceAll(strings.TrimSuffix(line, "\r"), "\t", "    ")
			for _, l := range wrap(escaped(line), width-4) {
				out = append(out, "    "+l)
			}
		}
	}
	return out
}

// wrap splits s into lines of at most n columns.
func wrap(s string, n int) []string {
	return strings.Split(ansi.Hardwrap(s, n, true), "\n")
}

func (m *tuiModel) renderDetail() string {
	d := m.detail
	run := d.run
	run.Asking = false // a finished run asks nothing
	title := m.theme.title.Render(escaped(d.name())) + "  " + m.theme.runChip(run)
	if d.run.Reason != "" {
		title += m.theme.title.Render(escaped(": " + d.run.Reason))
	}
	if d.run.PR > 0 {
		title += m.theme.title.Render(fmt.Sprintf("  PR #%d", d.run.PR))
	}
	var b strings.Builder
	b.WriteString(m.cut(title, m.width) + "\n\n")
	switch {
	case d.err != nil:
		b.WriteString(m.theme.bad.Render("  cannot read the run's events: "+untrusted(d.err.Error())) + "\n")
	case !d.loaded:
		b.WriteString(m.theme.dim.Render("  reading"+m.theme.ellipsis()) + "\n")
	case len(d.lines) == 0:
		b.WriteString(m.theme.dim.Render("  the run stored no events") + "\n")
	}
	end := min(d.top+m.detailRoom(), len(d.lines))
	for _, l := range d.lines[d.top:end] {
		b.WriteString("  " + l + "\n")
	}
	k := m.keys
	hint := m.theme.helpView(0).ShortHelpView([]bkey.Binding{k.Back, described(k.Down, "j/k pgup/pgdn g/G", "scroll"),
		described(k.Refresh, "r", "reload"), k.Help})
	if len(d.lines) > 0 {
		hint += m.theme.dim.Render(fmt.Sprintf("  %d-%d of %d", d.top+1, end, len(d.lines)))
	}
	b.WriteString("\n" + m.cut(hint, m.width))
	return b.String()
}
