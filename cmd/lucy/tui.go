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
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const tuiUsage = `Usage:
  lucy tui [--socket <path>] [--theme dark|light|mono] [--ascii] [--no-motion]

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

The header counts what needs you and what is live, over a tab bar; under 12 rows the tab bar is
dropped. The lists are tables whose columns drop as the terminal narrows, under 100 and under 60
columns. From 100 columns, every view shows the list on the left and the selected item's detail on the right;
under 100 there is one pane, enter opens the detail (j/k scroll it, q or esc go back), and under the
flights the selected flight's goal and path to takeoff stay shown. The runs list the live ones first.
A live run's detail is a read-only preview of its session, read once the cursor rests on it and only
for that run; under 100 columns there is none.
A confirmation is a box, shown whole: while the terminal is too small for it, y sends nothing.

Colours follow the terminal's background, dark until it says; --theme picks one, mono none, and
NO_COLOR set to any non-empty value turns colour off whatever --theme says. Every state is a glyph
and its word; --ascii draws the glyphs and the rest of the screen's marks in plain characters.

A run a Pilot is working has a spinner for its glyph, which moves only while such a run is on the
screen, and a row whose state changed at a refresh is highlighted for a moment. --no-motion turns
both off. A screen reader reads the CLI instead: lucy flights, lucy events, lucy decisions.

Keys: tab or 1-4 switch view (5 opens resources when configured), up/down or j/k move, enter open the run or the detail, a approve or answer a
decision, c cancel the flight, r refresh, ? every key, q or esc quit.
In a finished run: up/down or j/k, pgup/pgdn and g/G scroll, r reload, q or esc back.
`

// tuiRefresh is how often the dashboard reads the daemon again.
const tuiRefresh = 2 * time.Second

// tuiMaxRuns bounds the finished runs the dashboard keeps and shows, newest last; live runs are
// always kept.
const tuiMaxRuns = 200

var tuiTabs = []string{"flights", "runs", "decisions", "events"}
var tuiResourceTabs = []string{"flights", "runs", "decisions", "events", "resources"}

func (m *tuiModel) tabs() []string {
	if m.snap.status.Resources != nil {
		return tuiResourceTabs
	}
	return tuiTabs
}

func (m *tuiModel) tabName() string { return m.tabs()[m.tab] }

func runTUI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	theme := fs.String("theme", "", "")
	ascii := fs.Bool("ascii", false, "")
	still := fs.Bool("no-motion", false, "")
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
	m.motion = newTUIMotion(!*still, *ascii)
	var opts []tea.ProgramOption
	if noColor != "" {
		opts = append(opts, tea.WithColorProfile(tuiColorProfile(colorprofile.Detect(os.Stdout, os.Environ()))))
	}
	defer noHardTabs(os.Stdin.Fd())()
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
	// opened is the item whose detail one pane shows, under tuiWide columns, and paneTop its first
	// line shown.
	opened  string
	paneTop int
	// version is this binary's version, which the header shows beside the daemon's: a dashboard
	// left running across an upgrade is an older program than the daemon it reads.
	version string
	preview tuiPreview // the runs view's live preview
	// themeMode is --theme, or auto, which follows the terminal's background.
	themeMode string
	theme     tuiTheme
	keys      tuiKeys
	help      bool // the ? page is open
	helpTop   int  // its first line shown
	motion    tuiMotion
}

func newTUI(c *client.Client, attach func(string) *exec.Cmd) *tuiModel {
	m := &tuiModel{c: c, attach: attach, width: 100, height: 30, version: version, motion: newTUIMotion(true, false)}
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
	if s.runs, s.err = tuiRuns(ctx, c, s.live); s.err != nil {
		return s
	}
	if s.err = c.Call(ctx, api.MethodDecList, api.CatalogParams{}, &s.decisions); s.err != nil {
		return s
	}
	s.events, s.err = c.Events(ctx, api.EventsParams{AfterSeq: max(s.status.EventHead-20, 0), Limit: 20})
	return s
}

// tuiRuns reads the newest tuiMaxRuns runs, and before them every older run still live, counting
// the live ones per org into live. Its calls grow with what is live, not with the run history.
func tuiRuns(ctx context.Context, c *client.Client, live map[string]int) ([]api.RunInfo, error) {
	newest, err := c.Runs(ctx, api.RunsParams{Latest: true, Limit: tuiMaxRuns})
	if err != nil {
		return nil, err
	}
	for _, r := range newest.Runs {
		if tuiLive(r) {
			live[r.Org]++
		}
	}
	var older []api.RunInfo
	p := api.RunsParams{Live: true, Limit: 500}
	for {
		page, err := c.Runs(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Runs {
			// The newest are already counted; the rest of the pages are newer still.
			if len(newest.Runs) > 0 && r.Position >= newest.Runs[0].Position {
				return append(older, newest.Runs...), nil
			}
			live[r.Org]++
			older = append(older, r)
		}
		if !page.More {
			return append(older, newest.Runs...), nil
		}
		p.After = page.Next
	}
}

// Update handles msg, then points the preview at whatever the cursor is now on and starts the
// spinner if the screen now needs it. A spinner tick changes only the frame, so it checks neither.
func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if tick, ok := msg.(spinner.TickMsg); ok {
		return m, m.tickSpinner(tick)
	}
	cmd := m.update(msg)
	for _, more := range []tea.Cmd{m.syncPreview(), m.syncSpinner()} {
		if more != nil {
			cmd = tea.Batch(cmd, more)
		}
	}
	return m, cmd
}

func (m *tuiModel) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.BackgroundColorMsg:
		if m.themeMode == tuiThemeAuto && !m.theme.mono {
			m.theme = newTUITheme(msg.IsDark(), m.theme.mono, m.theme.ascii)
		}
	case tuiSnapshot:
		if msg.gen != m.gen {
			return nil
		}
		lit := m.lightChanges(msg)
		m.snap = msg
		m.tab = min(m.tab, len(m.tabs())-1)
		m.cursor = min(m.cursor, max(m.rows()-1, 0))
		m.followOpened()
		m.checkDecide()
		gen := m.gen
		next := tea.Tick(tuiRefresh, func(time.Time) tea.Msg { return tuiTick{gen} })
		if lit != nil {
			return tea.Batch(next, lit)
		}
		return next
	case tuiUnlit:
		if msg.seq == m.motion.seq {
			m.motion.lit = nil
		}
	case tuiRested:
		if msg.seq == m.preview.seq && m.preview.run != "" {
			return m.readPreview()
		}
	case tuiPreviewMore:
		if msg.seq == m.preview.seq {
			return m.readPreview()
		}
	case tuiPreviewRead:
		return m.tookPreview(msg)
	case tuiTick:
		if msg.gen != m.gen {
			return nil
		}
		return m.load()
	case tuiAttached:
		m.note = "detached; the session keeps running"
		if msg.err != nil {
			m.note = "lucy attach: " + msg.err.Error()
		}
		return m.load()
	case tuiCancelled:
		m.note = cancelledNote(msg)
		return m.load()
	case tuiDecided:
		m.note = decidedNote(msg)
		return m.load()
	case tuiEvents:
		if msg.gen != m.gen || m.detail == nil {
			return nil
		}
		m.detail.events, m.detail.err, m.detail.loaded = msg.events, msg.err, true
		m.layoutDetail()
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.width >= tuiWide {
			m.opened = ""
		}
		if m.detail != nil {
			m.layoutDetail()
		}
	case tea.KeyPressMsg:
		return m.keyPress(msg)
	}
	return nil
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
	if m.paneOpen() {
		switch {
		case bkey.Matches(msg, k.Back):
			m.opened = ""
			return nil
		case bkey.Matches(msg, k.Down):
			m.scrollPane(m.paneTop + 1)
			return nil
		case bkey.Matches(msg, k.Up):
			m.scrollPane(m.paneTop - 1)
			return nil
		}
	}
	if bkey.Matches(msg, k.NextView, k.PrevView, k.Views) {
		m.opened = ""
	}
	switch {
	case bkey.Matches(msg, k.Quit):
		return tea.Quit
	case bkey.Matches(msg, k.Help):
		m.help, m.helpTop = true, 0
	case bkey.Matches(msg, k.NextView):
		m.tab, m.cursor = (m.tab+1)%len(m.tabs()), 0
	case bkey.Matches(msg, k.PrevView):
		m.tab, m.cursor = (m.tab+len(m.tabs())-1)%len(m.tabs()), 0
	case bkey.Matches(msg, k.Views):
		if tab := int(msg.String()[0] - '1'); tab < len(m.tabs()) {
			m.tab, m.cursor = tab, 0
		}
	case bkey.Matches(msg, k.Down):
		m.cursor = min(m.cursor+1, max(m.rows()-1, 0))
	case bkey.Matches(msg, k.Up):
		m.cursor = max(m.cursor-1, 0)
	case bkey.Matches(msg, k.Refresh):
		if m.preview.err != nil {
			m.stopPreview()
		}
		return m.load()
	case bkey.Matches(msg, k.Cancel):
		m.askCancel()
	case bkey.Matches(msg, k.Act):
		m.startDecide()
	case bkey.Matches(msg, k.Open):
		if m.hasDetail() {
			if m.width < tuiWide {
				m.opened, m.paneTop, m.note = m.itemKey(m.cursor), 0, ""
			}
			return nil
		}
		if r, ok := m.selectedRun(); ok {
			m.note = ""
			if !tuiLive(r) {
				m.detail = &tuiDetail{run: r}
				return m.loadDetail()
			}
			m.stopPreview() // lucy attach reads the session from here
			return tea.ExecProcess(m.attach(r.Org+"/"+r.Run), func(err error) tea.Msg { return tuiAttached{err} })
		}
	}
	return nil
}

// followOpened keeps the cursor on the opened item across a refresh, so a key never acts on another
// one than the screen shows, and closes the detail of one that is gone.
func (m *tuiModel) followOpened() {
	if m.opened == "" || m.snap.err != nil {
		return
	}
	for i := range m.rows() {
		if m.itemKey(i) == m.opened {
			m.cursor = i
			return
		}
	}
	m.note, m.opened = untrusted(m.opened)+" is no longer listed", ""
}

// scrollPane scrolls the opened detail.
func (m *tuiModel) scrollPane(to int) {
	m.paneTop = max(0, min(to, len(m.detailPane(m.width-4))-1))
}

// runsNewestFirst are the runs as the runs view lists them: the live ones, then the finished, each
// newest first.
func (m *tuiModel) runsNewestFirst() []api.RunInfo {
	rs := append([]api.RunInfo(nil), m.snap.runs...)
	sort.SliceStable(rs, func(i, j int) bool {
		a, b := tuiLive(rs[i]), tuiLive(rs[j])
		if a != b {
			return a
		}
		return rs[i].Position > rs[j].Position
	})
	return rs
}

// selectedRun is the run under the cursor in the runs view.
func (m *tuiModel) selectedRun() (api.RunInfo, bool) {
	if m.tabName() != "runs" {
		return api.RunInfo{}, false
	}
	rs := m.runsNewestFirst()
	if m.cursor >= len(rs) {
		return api.RunInfo{}, false
	}
	return rs[m.cursor], true
}

func (m *tuiModel) rows() int {
	switch m.tabName() {
	case "flights":
		return len(m.snap.flights.Flights)
	case "runs":
		return len(m.snap.runs)
	case "decisions":
		return len(m.snap.decisions.Decisions)
	case "resources":
		return 1 + len(m.snap.status.Resources.Scopes) + len(m.snap.status.Resources.Decisions)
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

// tuiShort is the terminal height under which the dashboard drops its tab bar and spacing.
const tuiShort = 12

// render draws the dashboard, with the open confirmation in its box.
func (m *tuiModel) render() string {
	out, _ := m.frame()
	return out
}

// frame draws the dashboard: the header and tab bar, the view's list and, where there is room, the
// selected item's detail beside it, then the footer. ok is false when a confirmation is open and the
// terminal cannot show it whole. Everything a run, forge or config wrote is escaped with untrusted.
func (m *tuiModel) frame() (out string, ok bool) {
	short, two, open := m.height < tuiShort, m.twoPanes(), m.paneOpen()
	var top []string
	if short {
		top = append(top, m.header(m.tabName()+m.tabCount(m.tabName())))
	} else {
		top = append(top, m.header(""))
		if orgs := m.orgsLine(); orgs != "" {
			top = append(top, m.theme.dim.Render(m.cut(orgs, m.width)))
		}
	}
	top = append(top, m.warnings()...)
	if !short {
		top = append(top, m.tabBar())
		if !two && !open {
			top = append(top, m.theme.rule(m.width))
		}
	}

	var bottom []string
	if !short && !two && !open {
		bottom = append(bottom, "")
	}
	if m.note != "" {
		bottom = append(bottom, wrap(untrusted(m.note), max(m.width, 20))...)
	}
	keys := m.footer()
	if m.confirming() {
		keys = m.confirmKeys()
	}
	bottom = append(bottom, m.theme.helpView(m.width).ShortHelpView(keys))
	room := m.height - len(top) - len(bottom)

	var body []string
	placed := false
	switch {
	case two:
		room = max(room, 3)
		left := m.listWidth()
		right := m.width - left - 1
		list := m.box(m.listTitle(), m.list(left-4, room-2), left, room, m.theme.mark)
		var detail []string
		content := func() []string {
			if m.tabName() == "runs" {
				return m.runPane(right-4, room-2)
			}
			return m.detailPane(right - 4)
		}
		// An approval or an answer takes the detail's place when it fits there.
		if m.decide != nil {
			detail, placed = m.confirmBox(right, room, true)
		}
		if detail == nil {
			detail = m.box(m.paneTitle(), content(), right, room, m.theme.dim)
		}
		for i := range list {
			body = append(body, list[i]+" "+detail[i])
		}
	case open:
		lines := m.detailPane(m.width - 4)
		lines = lines[max(0, min(m.paneTop, len(lines)-1)):]
		body = m.box(m.paneTitle(), lines, m.width, max(room, 3), m.theme.mark)
	default:
		// The path shows only where the list keeps a few rows, and never beside a confirmation.
		rows := max(m.rows(), 1) + 1
		if strip := m.trackStrip(); !short && !m.confirming() && room-len(strip) >= min(rows, 4) {
			bottom = append(strip, bottom...)
			room -= len(strip)
		}
		body = m.list(m.width, max(room, 2))
	}
	lines := append(append(top, body...), bottom...)
	if m.confirming() && !placed {
		box, fits := m.confirmBox(min(m.width, 72), m.height, false)
		if !fits {
			return m.tooSmall(), false
		}
		lines = m.overlay(lines[:min(len(lines), m.height)], box)
	} else if placed && len(lines) > m.height {
		return m.tooSmall(), false
	}
	return strings.Join(lines, "\n"), true
}

// list is the table's column titles and the rows around the cursor, at most height lines, width
// columns wide.
func (m *tuiModel) list(width, height int) []string {
	head, lines := m.table()
	if len(lines) == 0 {
		return []string{"  " + m.theme.dim.Render("nothing here")}
	}
	var rows []string
	at := 0
	group, keys := m.runGroups(), m.rowKeys()
	for i, line := range lines {
		lead := "  "
		if group != nil && (i == 0 || group[i] != group[i-1]) {
			rows = append(rows, "  "+m.theme.dim.Render(group[i]))
		}
		lit := i < len(keys) && m.motion.lit[keys[i]]
		switch {
		case i == m.cursor:
			// The chips' own colours would end the selection's: draw the line plain.
			style := m.theme.selected
			if lit {
				style = style.Underline(true)
			}
			line, lead = style.Render(pad(ansi.Strip(line), width-2)), m.theme.marker()
			at = len(rows)
		case lit:
			line = m.theme.lit.Render(pad(ansi.Strip(line), width-2))
		}
		rows = append(rows, lead+line)
	}
	room := max(height-1, 1)
	start := max(0, min(at-room/2, len(rows)-room))
	return append([]string{"  " + m.theme.dim.Render(head)}, rows[start:min(start+room, len(rows))]...)
}

// runGroups is each row's heading in the runs view, or nil in the other views.
func (m *tuiModel) runGroups() []string {
	if m.tabName() != "runs" {
		return nil
	}
	var out []string
	for _, r := range m.runsNewestFirst() {
		g := "finished"
		if tuiLive(r) {
			g = "live"
		}
		out = append(out, g)
	}
	return out
}

// footer is the keys that act on what is under the cursor, then the ones that always do.
func (m *tuiModel) footer() []bkey.Binding {
	k := m.keys
	viewKeys := fmt.Sprintf("tab/1-%d", len(m.tabs()))
	var out []bkey.Binding
	if h := m.decideHint(); h != "" {
		out = append(out, described(k.Act, "a", strings.TrimPrefix(h, "a ")))
	}
	if r, ok := m.selectedRun(); ok {
		desc := "view"
		if tuiLive(r) {
			desc = "attach (view-only)"
		}
		out = append(out, described(k.Open, "enter", desc))
	}
	if m.hasDetail() && m.width < tuiWide && m.rows() > 0 && !m.paneOpen() {
		out = append(out, described(k.Open, "enter", "details"))
	}
	if _, _, ok := m.cancelTarget(); ok {
		out = append(out, described(k.Cancel, "c", "cancel flight"))
	}
	if m.paneOpen() {
		return append(out, k.Back, described(k.Down, "j/k", "scroll"), k.Help, described(k.NextView, viewKeys, "view"), k.Refresh)
	}
	return append(out, k.Help, described(k.NextView, viewKeys, "view"), described(k.Down, "j/k", "move"), k.Refresh, k.Quit)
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

// cut shortens s, which may be styled, to n columns, marking the cut.
func (m *tuiModel) cut(s string, n int) string {
	if n < 2 {
		return s
	}
	return ansi.Truncate(s, n, m.theme.ellipsis())
}
