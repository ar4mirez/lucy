package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	bkey "charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const tuiUsage = `Usage:
  lucy tui [--socket <path>] [--theme dark|light|mono] [--ascii]

A dashboard of lucy in the terminal (LUCY-VIEW-002): each org's flights, its runs and their
sessions, the decisions that wait on you, and the latest events, refreshed every two seconds. In
the decisions view, a settles the selected decision: it approves a held merge, as lucy approve does,
or answers a question with one of the options the Pilot offered, as lucy answer does, and sends
nothing until you confirm with y. Other decisions, and an answer in your own words, stay with the
CLI. c on a flight, in the flights or runs view, cancels it as lucy cancel does, after you confirm
with y (n or esc keeps it); a flight that already finished, or has no run to stop, is refused and
nothing is sent. Enter on a live run
hands the terminal to lucy attach, view-only, and comes back when you detach (q, Esc or Ctrl-C) or
the run ends. Enter on a finished run shows what it stored, the events lucy events --run lists.
Closing it touches no session.

Colours follow the terminal's background, dark until it says; --theme picks one, mono none, and
NO_COLOR set to any non-empty value turns colour off whatever --theme says. Every state is a glyph
and its word; --ascii draws the glyphs and the rest of the screen's marks in plain characters.

Keys: tab or 1-4 switch view, up/down or j/k move, enter open the run, a approve or answer a
decision, c cancel the flight, r refresh, ? every key, q or esc quit.
In a finished run: up/down or j/k, pgup/pgdn and g/G scroll, r reload, q or esc back.
`

// tuiRefresh is how often the dashboard reads the daemon again.
const tuiRefresh = 2 * time.Second

// tuiMaxRuns bounds the finished runs the dashboard keeps and shows, newest last; live runs are
// always kept.
const tuiMaxRuns = 200

var tuiTabs = []string{"flights", "runs", "decisions", "events"}

func runTUI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	theme := fs.String("theme", "", "")
	ascii := fs.Bool("ascii", false, "")
	if code, ok := parseFlags(fs, args, tuiUsage, "lucy tui --help", stdout, stderr); !ok {
		return code
	}
	switch *theme {
	case "":
		*theme = tuiThemeAuto
	case tuiThemeDark, tuiThemeLight, tuiThemeMono:
	default:
		fmt.Fprintf(stderr, "error: --theme is dark, light or mono, not %q\nhelp: run `lucy tui --help`\n", *theme)
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	m := newTUI(c, func(run string) *exec.Cmd { return tuiAttachCmd(self, c.Socket(), remoteTarget, run) })
	noColor := os.Getenv("NO_COLOR")
	m.setTheme(*theme, noColor, *ascii)
	var opts []tea.ProgramOption
	if noColor != "" {
		opts = append(opts, tea.WithColorProfile(tuiColorProfile(colorprofile.Detect(os.Stdout, os.Environ()))))
	}
	if _, err := tea.NewProgram(m, opts...).Run(); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

// tuiAttachCmd is the hand-off to lucy attach: this lucy, the same socket, view-only (no --input),
// so a keystroke in the dashboard's terminal never answers a question.
func tuiAttachCmd(self, sock, remote, run string) *exec.Cmd {
	args := []string{"attach", "--quit-keys", "--socket", sock, run}
	if remote != "" {
		args = []string{"--remote", remote, "attach", "--quit-keys", run}
	}
	return exec.Command(self, args...) // #nosec G204 -- lucy itself, attaching view-only to a run the daemon listed, over the socket or the same paired remote
}

// tuiSnapshot is what one refresh read. gen is the load that read it.
type tuiSnapshot struct {
	gen       int
	at        time.Time
	status    api.Status
	flights   api.FlightList
	runs      []api.RunInfo
	live      map[string]int
	decisions api.CatalogList
	events    api.EventsPage
	err       error
}

type tuiModel struct {
	c      *client.Client
	attach func(run string) *exec.Cmd
	snap   tuiSnapshot
	gen    int
	tab    int
	cursor int
	width  int
	height int
	note   string
	detail *tuiDetail // the open finished run, or nil for the dashboard
	// confirm is the flight a cancel asks y/n for, or nil when none is asked.
	confirm *tuiCancel
	// decide is the approval or answer being picked or confirmed, or nil when none is.
	decide *tuiDecide
	// version is this binary's version, which the header shows beside the daemon's: a dashboard
	// left running across an upgrade is an older program than the daemon it reads.
	version string
	// themeMode is --theme, or auto, which follows the terminal's background.
	themeMode string
	theme     tuiTheme
	keys      tuiKeys
	help      bool // the ? page is open
	helpTop   int  // its first line shown
}

func newTUI(c *client.Client, attach func(string) *exec.Cmd) *tuiModel {
	m := &tuiModel{c: c, attach: attach, width: 100, height: 30, version: version}
	m.setTheme(tuiThemeAuto, "", false)
	return m
}

// setTheme takes --theme, NO_COLOR and --ascii.
func (m *tuiModel) setTheme(mode, noColor string, ascii bool) {
	m.themeMode, m.theme, m.keys = mode, tuiThemeFor(mode, noColor, ascii), newTUIKeys(ascii)
}

type tuiTick struct{ gen int }
type tuiAttached struct{ err error }

func (m *tuiModel) Init() tea.Cmd {
	if m.themeMode == tuiThemeAuto && !m.theme.mono {
		return tea.Batch(m.load(), tea.RequestBackgroundColor)
	}
	return m.load()
}

// load reads the daemon once: only queries. Each load is a new generation, and only the newest
// generation's snapshot and tick carry on the refresh loop, so there is one loop at a time.
func (m *tuiModel) load() tea.Cmd {
	m.gen++
	c, gen := m.c, m.gen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		defer cancel()
		s := readSnapshot(ctx, c)
		s.gen = gen
		return s
	}
}

func tuiLive(r api.RunInfo) bool { return r.State == "queued" || r.State == "leased" }

func readSnapshot(ctx context.Context, c *client.Client) tuiSnapshot {
	s := tuiSnapshot{at: time.Now(), live: map[string]int{}}
	if s.status, s.err = c.Status(ctx); s.err != nil {
		return s
	}
	if s.err = c.Call(ctx, api.MethodFlights, api.NoParams{}, &s.flights); s.err != nil {
		return s
	}
	var after int64
	var older []api.RunInfo
	for {
		page, err := c.Runs(ctx, api.RunsParams{After: after, Limit: 500})
		if err != nil {
			s.err = err
			return s
		}
		for _, r := range page.Runs {
			if tuiLive(r) {
				s.live[r.Org]++
			}
		}
		s.runs = append(s.runs, page.Runs...)
		if n := len(s.runs) - tuiMaxRuns; n > 0 {
			for _, r := range s.runs[:n] {
				if tuiLive(r) {
					older = append(older, r)
				}
			}
			s.runs = s.runs[n:]
		}
		if !page.More {
			break
		}
		after = page.Next
	}
	s.runs = append(older, s.runs...)
	if s.err = c.Call(ctx, api.MethodDecList, api.CatalogParams{}, &s.decisions); s.err != nil {
		return s
	}
	s.events, s.err = c.Events(ctx, api.EventsParams{AfterSeq: max(s.status.EventHead-20, 0), Limit: 20})
	return s
}

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.BackgroundColorMsg:
		if m.themeMode == tuiThemeAuto && !m.theme.mono {
			m.theme = newTUITheme(msg.IsDark(), m.theme.mono, m.theme.ascii)
		}
	case tuiSnapshot:
		if msg.gen != m.gen {
			return m, nil
		}
		m.snap = msg
		m.cursor = min(m.cursor, max(m.rows()-1, 0))
		m.checkDecide()
		gen := m.gen
		return m, tea.Tick(tuiRefresh, func(time.Time) tea.Msg { return tuiTick{gen} })
	case tuiTick:
		if msg.gen != m.gen {
			return m, nil
		}
		return m, m.load()
	case tuiAttached:
		m.note = "detached; the session keeps running"
		if msg.err != nil {
			m.note = "lucy attach: " + msg.err.Error()
		}
		return m, m.load()
	case tuiCancelled:
		m.note = cancelledNote(msg)
		return m, m.load()
	case tuiDecided:
		m.note = decidedNote(msg)
		return m, m.load()
	case tuiEvents:
		if msg.gen != m.gen || m.detail == nil {
			return m, nil
		}
		m.detail.events, m.detail.err, m.detail.loaded = msg.events, msg.err, true
		m.layoutDetail()
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.detail != nil {
			m.layoutDetail()
		}
	case tea.KeyPressMsg:
		return m, m.keyPress(msg)
	}
	return m, nil
}

// keyPress gives a key to whatever is open: the ? page, the stored run, a confirmation, or else the
// dashboard.
func (m *tuiModel) keyPress(msg tea.KeyPressMsg) tea.Cmd {
	k := m.keys
	switch {
	case m.help:
		return m.helpKey(msg)
	case m.detail != nil:
		return m.detailKey(msg)
	case m.confirm != nil:
		return m.confirmKey(msg)
	case m.decide != nil:
		return m.decideKey(msg)
	}
	switch {
	case bkey.Matches(msg, k.Quit):
		return tea.Quit
	case bkey.Matches(msg, k.Help):
		m.help, m.helpTop = true, 0
	case bkey.Matches(msg, k.NextView):
		m.tab, m.cursor = (m.tab+1)%len(tuiTabs), 0
	case bkey.Matches(msg, k.PrevView):
		m.tab, m.cursor = (m.tab+len(tuiTabs)-1)%len(tuiTabs), 0
	case bkey.Matches(msg, k.Views):
		m.tab, m.cursor = int(msg.String()[0]-'1'), 0
	case bkey.Matches(msg, k.Down):
		m.cursor = min(m.cursor+1, max(m.rows()-1, 0))
	case bkey.Matches(msg, k.Up):
		m.cursor = max(m.cursor-1, 0)
	case bkey.Matches(msg, k.Refresh):
		return m.load()
	case bkey.Matches(msg, k.Cancel):
		m.askCancel()
	case bkey.Matches(msg, k.Act):
		m.startDecide()
	case bkey.Matches(msg, k.Open):
		if r, ok := m.selectedRun(); ok {
			m.note = ""
			if !tuiLive(r) {
				m.detail = &tuiDetail{run: r}
				return m.loadDetail()
			}
			return tea.ExecProcess(m.attach(r.Org+"/"+r.Run), func(err error) tea.Msg { return tuiAttached{err} })
		}
	}
	return nil
}

// runsNewestFirst are the runs as the runs view lists them.
func (m *tuiModel) runsNewestFirst() []api.RunInfo {
	rs := append([]api.RunInfo(nil), m.snap.runs...)
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Position > rs[j].Position })
	return rs
}

// selectedRun is the run under the cursor in the runs view.
func (m *tuiModel) selectedRun() (api.RunInfo, bool) {
	if tuiTabs[m.tab] != "runs" {
		return api.RunInfo{}, false
	}
	rs := m.runsNewestFirst()
	if m.cursor >= len(rs) {
		return api.RunInfo{}, false
	}
	return rs[m.cursor], true
}

func (m *tuiModel) rows() int {
	switch tuiTabs[m.tab] {
	case "flights":
		return len(m.snap.flights.Flights)
	case "runs":
		return len(m.snap.runs)
	case "decisions":
		return len(m.snap.decisions.Decisions)
	}
	return len(m.snap.events.Events)
}

func (m *tuiModel) View() tea.View {
	content := ""
	if m.help {
		content = m.renderHelp()
	} else if m.detail != nil {
		content = m.renderDetail()
	} else {
		content = m.render()
	}
	v := tea.NewView(content)
	v.AltScreen = true
	return v
}

// render draws the dashboard. Everything a run, forge or config wrote is escaped with untrusted.
func (m *tuiModel) render() string {
	var b strings.Builder
	head := "lucy tui " + untrusted(m.version)
	daemon := m.snap.status.ServerVersion
	if daemon != "" {
		head += " (daemon " + untrusted(daemon) + ")"
	}
	fmt.Fprintf(&b, "%s  %s\n", m.theme.title.Render(head), m.theme.dim.Render(m.orgsLine()))
	if daemon != "" && daemon != m.version {
		b.WriteString(m.theme.warn.Render(m.cut(fmt.Sprintf("version mismatch: this is %s, the daemon is %s. Quit, check PATH with lucy --version, start lucy tui again",
			untrusted(m.version), untrusted(daemon)), m.width-2)) + "\n")
	}
	for i, t := range tuiTabs {
		label := fmt.Sprintf(" [%d] %s%s ", i+1, t, m.tabCount(t))
		if i == m.tab {
			label = m.theme.active.Render(label)
		}
		b.WriteString(label)
	}
	b.WriteString("\n\n")
	if m.snap.err != nil {
		b.WriteString(m.theme.bad.Render("cannot read the daemon: "+untrusted(m.snap.err.Error())) + "\n")
	}
	lines := m.lines()
	if len(lines) == 0 {
		b.WriteString(m.theme.dim.Render("  nothing here") + "\n")
	}
	room := max(m.height-7, 3)
	if daemon != "" && daemon != m.version {
		room = max(room-1, 3)
	}
	var prompt []string
	if m.decide != nil {
		prompt = m.decidePrompt()
		room = max(room-len(prompt)+1, 3)
	}
	start := max(0, min(m.cursor-room/2, len(lines)-room))
	for i := start; i < len(lines) && i < start+room; i++ {
		line, lead := m.cut(lines[i], m.width-2), "  "
		if i == m.cursor {
			// The chips' own colours would end the selection's: draw the line plain.
			line, lead = m.theme.selected.Render(ansi.Strip(line)), m.theme.marker()
		}
		b.WriteString(lead + line + "\n")
	}
	b.WriteString("\n")
	if m.note != "" {
		b.WriteString(untrusted(m.note) + "\n")
	}
	if m.confirm != nil {
		b.WriteString(m.theme.warn.Render(m.cut(untrusted(m.confirm.prompt()), m.width-2)))
		return b.String()
	}
	if prompt != nil {
		b.WriteString(strings.Join(prompt, "\n"))
		return b.String()
	}
	b.WriteString(m.theme.helpView(m.width).ShortHelpView(m.footer()))
	return b.String()
}

// footer is the keys that act on what is under the cursor, then the ones that always do.
func (m *tuiModel) footer() []bkey.Binding {
	k := m.keys
	var out []bkey.Binding
	if h := m.decideHint(); h != "" {
		out = append(out, described(k.Act, "a", h))
	}
	if r, ok := m.selectedRun(); ok {
		desc := "view"
		if tuiLive(r) {
			desc = "attach (view-only)"
		}
		out = append(out, described(k.Open, "enter", desc))
	}
	if _, _, ok := m.cancelTarget(); ok {
		out = append(out, described(k.Cancel, "c", "cancel flight"))
	}
	return append(out, k.Help, described(k.NextView, "tab/1-4", "view"), described(k.Down, "j/k", "move"), k.Refresh, k.Quit)
}

// tabCount is a tab's row count in parentheses, with a space before it, or nothing for the events
// tab, which shows only the latest few. The digit before a tab's name is the key to press; the
// count is what is in it.
func (m *tuiModel) tabCount(tab string) string {
	switch tab {
	case "flights":
		return fmt.Sprintf(" (%d)", len(m.snap.flights.Flights))
	case "runs":
		return fmt.Sprintf(" (%d)", len(m.snap.runs))
	case "decisions":
		return fmt.Sprintf(" (%d)", len(m.snap.decisions.Decisions))
	}
	return ""
}

// orgsLine counts each org's flights and live runs.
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
	noRunner := map[string]bool{}
	for _, f := range m.snap.flights.Flights {
		if f.Waiting != "" && !noRunner[f.Org] {
			noRunner[f.Org] = true
			parts = append(parts, fmt.Sprintf("%s: no runner is connected, start one with lucy runner --org %s", untrusted(f.Org), untrusted(f.Org)))
		}
	}
	waiting := len(m.snap.decisions.Decisions)
	parts = append(parts, fmt.Sprintf("%d decisions wait on you", waiting))
	return strings.Join(parts, m.theme.separator())
}

func (m *tuiModel) lines() []string {
	var out []string
	switch tuiTabs[m.tab] {
	case "flights":
		for _, f := range m.snap.flights.Flights {
			goal := untrusted(f.Goal)
			if f.Waiting != "" {
				goal = "[waiting: no runner] " + goal
			}
			out = append(out, fmt.Sprintf("%-28s %s %-14s runs %-3d %s", untrusted(f.Org+"/"+f.Name), pad(m.theme.flightChip(f.State), 12),
				condText(f.Ready), f.Runs, goal))
		}
	case "runs":
		for _, r := range m.runsNewestFirst() {
			extra := r.Reason
			if r.PR > 0 {
				extra = fmt.Sprintf("PR #%d", r.PR)
			}
			out = append(out, fmt.Sprintf("%-28s %s %-10s %s %s", untrusted(r.Org+"/"+r.Run), pad(m.theme.runChip(r), 18), untrusted(r.Placement),
				r.Activity.Local().Format("15:04:05"), untrusted(extra)))
		}
	case "decisions":
		for _, d := range m.snap.decisions.Decisions {
			out = append(out, fmt.Sprintf("%-10s %s %-20s %s", d.ID, pad(m.theme.decisionChip(d.Lifecycle), 10), untrusted(d.Scope), untrusted(d.Summary)))
		}
	default:
		evs := m.snap.events.Events
		for i := len(evs) - 1; i >= 0; i-- {
			e := evs[i]
			out = append(out, fmt.Sprintf("%-6d %s %-24s %-22s %s", e.Seq, e.Time.Local().Format("15:04:05"), untrusted(e.Type),
				untrusted(e.Stream), untrusted(e.Actor)))
		}
	}
	return out
}

// cut shortens s, which may be styled, to n columns, marking the cut.
func (m *tuiModel) cut(s string, n int) string {
	if n < 2 {
		return s
	}
	return ansi.Truncate(s, n, m.theme.ellipsis())
}
