package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	bkey "charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

// The detail view is what enter opens on a finished run. lucy attach ends as soon as it has printed
// such a run, so handing the terminal to it only flashed the screen; the dashboard shows what the
// run stored itself instead. The stream is finished, so it is read once and nothing refreshes while
// the view is open. From tuiWide columns the run's facts are in a box beside its output.

// tuiDetail is the open detail view of one finished run.
type tuiDetail struct {
	run    api.RunInfo
	loaded bool
	events []api.EventInfo
	err    error
	view   viewport.Model // the events as shown, wrapped to the width
	ready  bool           // whether view is made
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

// detailRoom is how many lines of events fit in their box, between the title and the hint.
func (m *tuiModel) detailRoom() int { return max(m.height-4, 3) }

// detailSide is the columns of the box of the run's facts, or 0 where there is none.
func (m *tuiModel) detailSide() int {
	if m.width < tuiWide {
		return 0
	}
	return min(m.width/3, 40)
}

// detailWidth is the columns of the box of the run's output, its border included.
func (m *tuiModel) detailWidth() int {
	if side := m.detailSide(); side > 0 {
		return m.width - side - 1
	}
	return m.width
}

// layoutDetail wraps the open run's events to their box and keeps the place in them.
func (m *tuiModel) layoutDetail() {
	d := m.detail
	if !d.ready {
		d.view, d.ready = viewport.New(), true
	}
	k := m.keys
	d.view.KeyMap = viewport.KeyMap{Up: k.Up, Down: k.Down, PageUp: k.PageUp, PageDown: k.PageDown}
	width := max(m.detailWidth()-4, 20)
	d.view.SetWidth(width)
	d.view.SetHeight(m.detailRoom())
	d.view.SetContentLines(eventLines(d.events, width))
	d.view.SetYOffset(d.view.YOffset())
}

func (m *tuiModel) detailKey(k tea.KeyPressMsg) tea.Cmd {
	d, keys := m.detail, m.keys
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
	case bkey.Matches(k, keys.Top):
		d.view.GotoTop()
	case bkey.Matches(k, keys.Bottom):
		d.view.GotoBottom()
	default:
		var cmd tea.Cmd
		d.view, cmd = d.view.Update(k)
		return cmd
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
		title += m.theme.title.Render(escaped(untab(": " + d.run.Reason)))
	}
	if d.run.PR > 0 {
		title += m.theme.title.Render(fmt.Sprintf("  PR #%d", d.run.PR))
	}
	var lines []string
	switch {
	case d.err != nil:
		lines = prose(m.theme.bad.Render("cannot read the run's events: "+untrusted(d.err.Error())), m.detailWidth()-4)
	case !d.loaded:
		lines = []string{m.theme.dim.Render("reading" + m.theme.ellipsis())}
	case d.view.TotalLineCount() == 0:
		lines = []string{m.theme.dim.Render("the run stored no events")}
	default:
		lines = strings.Split(d.view.View(), "\n")
	}
	high := m.detailRoom() + 2
	body := m.box("Stored output", lines, m.detailWidth(), high, m.theme.mark)
	if side := m.detailSide(); side > 0 {
		facts := m.box("Run", m.storedFacts(side-4), side, high, m.theme.dim)
		for i := range body {
			body[i] = facts[i] + " " + body[i]
		}
	}
	k := m.keys
	hint := m.theme.helpView(0).ShortHelpView([]bkey.Binding{k.Back, described(k.Down, "j/k pgup/pgdn g/G", "scroll"),
		described(k.Refresh, "r", "reload"), k.Help})
	if total := d.view.TotalLineCount(); total > 0 {
		top := d.view.YOffset()
		hint += m.theme.dim.Render(fmt.Sprintf("  %d-%d of %d", top+1, min(top+m.detailRoom(), total), total))
	}
	return m.cut(title, m.width) + "\n" + strings.Join(body, "\n") + "\n" + m.cut(hint, m.width)
}

// storedFacts is what the last refresh read of the open run, and its flight's path.
func (m *tuiModel) storedFacts(width int) []string {
	run := m.detail.run
	run.Asking = false
	p := &tuiPaneText{m: m, width: max(width, 1)}
	p.add(m.theme.title.Render(escaped(run.Run)) + "  " + m.theme.runChip(run))
	p.gap()
	p.field("on", untrusted(run.Placement))
	m.runFields(p, run)
	if m.detail.loaded {
		p.field("events", strconv.Itoa(len(m.detail.events)))
	}
	if f, ok := m.findFlight(run.Org, run.Flight); ok {
		p.gap()
		p.lines = append(p.lines, m.track(f, p.width)...)
	}
	return p.lines
}
