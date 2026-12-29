package main

import (
	"strings"

	bkey "charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
)

// The dashboard has one keymap: Update matches keys against it, and the footer and the ? page are
// written from the same bindings.

type tuiKeys struct {
	// The dashboard.
	Quit, NextView, PrevView, Views, Down, Up, Open, Act, Cancel, Refresh, Help bkey.Binding
	// The stored run view.
	Back, Interrupt, PageDown, PageUp, Top, Bottom bkey.Binding
	// The confirmations: a cancel takes Y and N too, an approval or an answer only y and n.
	CancelYes, CancelNo, SendYes, SendNo, Drop, Pick bkey.Binding
}

func bind(help, desc string, keys ...string) bkey.Binding {
	return bkey.NewBinding(bkey.WithKeys(keys...), bkey.WithHelp(help, desc))
}

// described is b with another line of help.
func described(b bkey.Binding, help, desc string) bkey.Binding {
	b.SetHelp(help, desc)
	return b
}

func newTUIKeys(ascii bool) tuiKeys {
	up, down, left, right := "↑", "↓", "←", "→"
	if ascii {
		up, down, left, right = "up", "down", "left", "right"
	}
	return tuiKeys{
		Quit:     bind("q", "quit", "q", "ctrl+c", "esc"),
		NextView: bind("tab "+right+" l", "next view", "tab", "right", "l"),
		PrevView: bind("shift+tab "+left+" h", "previous view", "shift+tab", "left", "h"),
		Views:    bind("1-5", "flights, runs, decisions, events, resources (5 when configured)", "1", "2", "3", "4", "5"),
		Down:     bind(down+" j", "move down", "down", "j"),
		Up:       bind(up+" k", "move up", "up", "k"),
		Open:     bind("enter", "a live run: attach; a finished one: show; else details", "enter"),
		Act:      bind("a", "approve the merge or answer the question (decisions)", "a"),
		Cancel:   bind("c", "cancel the flight (flights, runs)", "c"),
		Refresh:  bind("r", "refresh", "r"),
		Help:     bind("?", "help", "?"),

		Back:      bind("q/esc", "back", "q", "esc"),
		Interrupt: bind("ctrl+c", "quit", "ctrl+c"),
		PageDown:  bind("pgdn space", "page down", "pgdown", "space"),
		PageUp:    bind("pgup", "page up", "pgup"),
		Top:       bind("g home", "top", "home", "g"),
		Bottom:    bind("G end", "bottom", "end", "G"),

		CancelYes: bind("y", "cancel the flight", "y", "Y"),
		CancelNo:  bind("n/q/esc", "keep the flight", "n", "N", "q", "esc"),
		SendYes:   bind("y", "send the approval or the answer", "y"),
		SendNo:    bind("n", "send nothing", "n"),
		Drop:      bind("esc", "cancel", "q", "esc"),
		Pick:      bind("1-9", "pick an offered answer", "1", "2", "3", "4", "5", "6", "7", "8", "9"),
	}
}

// tuiKeyGroup is one heading of the ? page.
type tuiKeyGroup struct {
	title string
	keys  []bkey.Binding
}

func (k tuiKeys) groups() []tuiKeyGroup {
	return []tuiKeyGroup{
		{"Views", []bkey.Binding{k.Views, k.NextView, k.PrevView}},
		{"Lists", []bkey.Binding{k.Down, k.Up, k.Open, k.Act, k.Cancel, k.Refresh,
			described(k.Back, "q/esc", "back from an opened detail")}},
		{"A finished run", []bkey.Binding{described(k.Down, k.Down.Help().Key, "scroll down"), described(k.Up, k.Up.Help().Key, "scroll up"),
			k.PageDown, k.PageUp, k.Top, k.Bottom, described(k.Refresh, "r", "reload"), k.Back}},
		{"Confirming (nothing is sent without y)", []bkey.Binding{k.Pick, described(k.SendYes, "y", "yes, send it"),
			described(k.CancelNo, "n/q/esc", "no, send nothing")}},
		{"Anywhere", []bkey.Binding{k.Help, described(k.Quit, "q esc", "quit, from the lists"), k.Interrupt}},
	}
}

func (m *tuiModel) helpLines() []string {
	h := m.theme.helpView(0)
	var out []string
	for _, g := range m.keys.groups() {
		out = append(out, m.theme.title.Render(g.title))
		for _, l := range strings.Split(h.FullHelpView([][]bkey.Binding{g.keys}), "\n") {
			out = append(out, "  "+l)
		}
	}
	return out
}

// helpRoom is how many lines of the ? page fit between its title and its hint.
func (m *tuiModel) helpRoom() int { return max(m.height-4, 3) }

// helpKey closes the ? page or scrolls it; no other key does anything under it.
func (m *tuiModel) helpKey(k tea.KeyPressMsg) tea.Cmd {
	switch {
	case bkey.Matches(k, m.keys.Interrupt):
		return tea.Quit
	case bkey.Matches(k, m.keys.Help, m.keys.Back):
		m.help = false
	case bkey.Matches(k, m.keys.Down):
		m.helpTop++
	case bkey.Matches(k, m.keys.Up):
		m.helpTop--
	}
	m.helpTop = max(0, min(m.helpTop, len(m.helpLines())-m.helpRoom()))
	return nil
}

func (m *tuiModel) renderHelp() string {
	lines := m.helpLines()
	top := max(0, min(m.helpTop, len(lines)-m.helpRoom()))
	var b strings.Builder
	b.WriteString(m.theme.title.Render("lucy tui keys") + "\n\n")
	for _, l := range lines[top:min(top+m.helpRoom(), len(lines))] {
		b.WriteString(m.cut(l, m.width) + "\n")
	}
	hint := []bkey.Binding{described(m.keys.Back, "q/esc/?", "back")}
	if len(lines) > m.helpRoom() {
		hint = append(hint, described(m.keys.Down, "j/k", "scroll"))
	}
	b.WriteString("\n" + m.theme.helpView(m.width).ShortHelpView(hint))
	return b.String()
}
