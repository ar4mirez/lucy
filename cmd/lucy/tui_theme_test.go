package main

import (
	"image/color"
	"math"
	"os/exec"
	"strings"
	"testing"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/ar4mirez/lucy/internal/api"
)

// The oracle is the redesign's first step (issue 258 follow-on): dark, light, mono and NO_COLOR
// themes; a glyph and a word for every state, plain characters under --ascii; one keymap behind the
// footer and the ? page; and every key keeping its meaning.

// hasColor is whether s sets a foreground or a background colour.
func hasColor(s string) bool {
	for _, seq := range []string{"38;2;", "48;2;", "38;5;", "48;5;"} {
		if strings.Contains(s, seq) {
			return true
		}
	}
	return false
}

func themeModel(mode, noColor string, ascii bool) *tuiModel {
	m := newTUI(nil, func(string) *exec.Cmd { return exec.Command("true") })
	m.setTheme(mode, noColor, ascii)
	m.Update(tuiSnap())
	return m
}

func TestTUIThemeSelection(t *testing.T) {
	light, dark := tea.BackgroundColorMsg{Color: color.White}, tea.BackgroundColorMsg{Color: color.Black}
	for _, c := range []struct {
		mode, noColor       string
		isDark, mono, asked bool
	}{
		{mode: tuiThemeAuto, isDark: true, asked: true},
		{mode: tuiThemeDark, isDark: true},
		{mode: tuiThemeLight},
		{mode: tuiThemeMono, isDark: true, mono: true},
		{mode: tuiThemeAuto, noColor: "1", isDark: true, mono: true},
		{mode: tuiThemeAuto, noColor: "yes", isDark: true, mono: true},
		{mode: tuiThemeLight, noColor: "0", mono: true},
	} {
		m := themeModel(c.mode, c.noColor, false)
		if m.theme.dark != c.isDark || m.theme.mono != c.mono {
			t.Errorf("%s NO_COLOR=%q: dark %v mono %v", c.mode, c.noColor, m.theme.dark, m.theme.mono)
		}
		if hasColor(m.render()) == c.mono {
			t.Errorf("%s NO_COLOR=%q: colour is %v:\n%q", c.mode, c.noColor, !c.mono, m.render())
		}
		m.c = tuiClient(t, &tuiDaemon{})
		_, batched := m.Init()().(tea.BatchMsg)
		if batched != c.asked {
			t.Errorf("%s NO_COLOR=%q: asks for the background %v", c.mode, c.noColor, batched)
		}
		// Only auto follows what the terminal answers.
		for _, bg := range []tea.BackgroundColorMsg{light, dark, light} {
			m.Update(bg)
			want := c.isDark
			if c.mode == tuiThemeAuto && !c.mono {
				want = bg.IsDark()
			}
			if m.theme.dark != want {
				t.Errorf("%s NO_COLOR=%q: after %v, dark %v", c.mode, c.noColor, bg.Color, m.theme.dark)
			}
		}
	}
}

// NO_COLOR forces a profile without colour, and raises none for a terminal that had less.
func TestTUINoColorProfile(t *testing.T) {
	for detected, want := range map[colorprofile.Profile]colorprofile.Profile{
		colorprofile.TrueColor: colorprofile.ASCII, colorprofile.ANSI: colorprofile.ASCII,
		colorprofile.ASCII: colorprofile.ASCII, colorprofile.NoTTY: colorprofile.NoTTY,
	} {
		if got := tuiColorProfile(detected); got != want {
			t.Errorf("%v: %v", detected, got)
		}
	}
}

// Without colour the selected line is still marked and reversed.
func TestTUISelectionShowsWithoutColour(t *testing.T) {
	out := themeModel(tuiThemeMono, "", false).render()
	if !strings.Contains(ansi.Strip(out), "▌ acme/f1") || !strings.Contains(out, "\x1b[7m") {
		t.Fatalf("no mark or reverse:\n%q", out)
	}
}

// contrast is the WCAG contrast ratio of two colours.
func contrast(a, b string) float64 {
	lum := func(s string) float64 {
		r, g, bl, _ := lipgloss.Color(s).RGBA()
		lin := func(v uint32) float64 {
			x := float64(v) / 0xffff
			if x <= 0.04045 {
				return x / 12.92
			}
			return math.Pow((x+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(bl)
	}
	x, y := lum(a), lum(b)
	return (max(x, y) + 0.05) / (min(x, y) + 0.05)
}

func TestTUIPaletteIsReadable(t *testing.T) {
	for name, r := range map[string]tuiRole{"accent": tuiAccent, "pink": tuiPink, "muted": tuiMuted, "ok": tuiOK,
		"amber": tuiAmber, "bad": tuiBad, "info": tuiInfo,
		"brand l": tuiBrand[0], "brand u": tuiBrand[1], "brand c": tuiBrand[2], "brand y": tuiBrand[3]} {
		if d, l := contrast(r.dark, "#0f1117"), contrast(r.light, "#fbfbfd"); d < 4.5 || l < 4.5 {
			t.Errorf("%s: contrast %.1f on dark, %.1f on light", name, d, l)
		}
	}
	if contrast(tuiSelectFg.dark, tuiSelectBg.dark) < 4.5 || contrast(tuiSelectFg.light, tuiSelectBg.light) < 4.5 ||
		contrast(tuiSelectFg.dark, tuiLitBg.dark) < 4.5 || contrast(tuiSelectFg.light, tuiLitBg.light) < 4.5 ||
		contrast(tuiOnAccent.dark, tuiAccent.dark) < 4.5 || contrast(tuiOnAccent.light, tuiAccent.light) < 4.5 {
		t.Error("the selection or the active tab is hard to read")
	}
}

func TestTUIStateChips(t *testing.T) {
	th := tuiThemeFor(tuiThemeDark, "", false)
	plain := tuiThemeFor(tuiThemeDark, "", true)
	check := func(kind, state, glyph, ascii string) {
		t.Helper()
		var got, gotASCII string
		switch kind {
		case "flight":
			got, gotASCII = th.flightChip(state), plain.flightChip(state)
		case "run":
			got, gotASCII = th.runChip(api.RunInfo{State: state}), plain.runChip(api.RunInfo{State: state})
		default:
			got, gotASCII = th.decisionChip(state), plain.decisionChip(state)
		}
		if ansi.Strip(got) != glyph+" "+state || ansi.Strip(gotASCII) != ascii+" "+state {
			t.Errorf("%s %s: %q and %q", kind, state, ansi.Strip(got), ansi.Strip(gotASCII))
		}
	}
	for state, g := range map[string][2]string{"dispatched": {"○", "o"}, "flying": {"▶", ">"}, "asking": {"?", "?"},
		"review": {"◐", "~"}, "holding": {"‖", "="}, "takeoff": {"✓", "+"}, "outside": {"↗", "^"}, "grounded": {"■", "x"},
		"reported": {"✓", "+"}, "pushed": {"↑", "^"}} {
		check("flight", state, g[0], g[1])
	}
	for state, g := range map[string][2]string{"queued": {"○", "o"}, "leased": {"▶", ">"}, "done": {"✓", "+"},
		"failed": {"✗", "x"}, "stopped": {"■", "-"}, "lost": {"◌", "%"}, "needs_owner": {"!", "!"}, "handoff": {"↷", "~"}} {
		check("run", state, g[0], g[1])
	}
	for state, g := range map[string][2]string{"open": {"●", "*"}, "answered": {"✓", "+"}, "superseded": {"↷", "~"},
		"archived": {"■", "-"}} {
		check("decision", state, g[0], g[1])
	}
	for got, want := range map[string]string{
		th.flightChip(""):    "· not flown",
		plain.flightChip(""): ". not flown",
		th.decisionChip(""):  "● open",
		th.flightChip("new"): "· new",
		th.runChip(api.RunInfo{State: "leased", Asking: true}): "? leased, asking",
		plain.flightChip("x\x1b[2K"):                           `. x\u001B[2K`,
	} {
		if ansi.Strip(got) != want {
			t.Errorf("chip %q, want %q", ansi.Strip(got), want)
		}
	}
	if pad(th.flightChip("flying"), 12) != th.flightChip("flying")+"    " {
		t.Error("a styled chip is not padded by its shown width")
	}
}

// --ascii draws every screen of the dashboard in ASCII.
func TestTUIASCIIScreens(t *testing.T) {
	m := themeModel(tuiThemeDark, "", true)
	m.width, m.height = 200, 60
	snap := tuiSnap()
	snap.gen = m.gen
	snap.flights.Flights[0].Goal = "fix it"
	snap.decisions.Decisions = []api.CatalogDecision{tuiQuestion}
	snap.decisions.Decisions[0].Body = "Which account? (staging | production)"
	m.Update(snap)
	screens := []string{}
	for _, keys := range [][]string{{"1"}, {"2"}, {"3"}, {"a"}, {"esc", "4"}, {"?"}} {
		for _, k := range keys {
			m.Update(key(k))
		}
		screens = append(screens, ansi.Strip(m.View().Content))
	}
	for _, s := range screens {
		if i := strings.IndexFunc(s, func(r rune) bool { return r > unicode.MaxASCII }); i >= 0 {
			t.Errorf("not ASCII at %q:\n%s", s[i:min(i+12, len(s))], s)
		}
	}
}

func TestTUIFooterAndHelpPageComeFromTheKeymap(t *testing.T) {
	m := themeModel(tuiThemeDark, "", false)
	if want := "c cancel flight  ? help  tab/1-4 view  j/k move  r refresh  q quit"; !strings.Contains(screen(m), want) {
		t.Fatalf("no footer %q:\n%s", want, screen(m))
	}
	m.width = 44
	if out := screen(m); !strings.Contains(out, "? help") || !strings.HasSuffix(out, "…") {
		t.Fatalf("a narrow footer:\n%s", out)
	}
	m.width, m.height = 100, 60
	m.Update(key("?"))
	out := ansi.Strip(m.View().Content)
	for _, g := range m.keys.groups() {
		for _, b := range g.keys {
			if !strings.Contains(out, b.Help().Key) || !strings.Contains(out, b.Help().Desc) {
				t.Errorf("the ? page lacks %q %q:\n%s", b.Help().Key, b.Help().Desc, out)
			}
		}
	}
	// Under the page no other key acts; ?, q and esc close it.
	for _, close := range []string{"?", "q", "esc"} {
		m.help = true
		for _, k := range []string{"2", "c", "a", "r", "enter", "y"} {
			if _, cmd := m.Update(key(k)); cmd != nil || m.tab != 0 || m.confirm != nil || m.decide != nil {
				t.Fatalf("%s acted under the ? page", k)
			}
		}
		if _, cmd := m.Update(key(close)); cmd != nil || m.help {
			t.Fatalf("%s did not close the ? page", close)
		}
	}
	// A short terminal scrolls it.
	m.height = 10
	m.Update(key("?"))
	first := m.View().Content
	m.Update(key("j"))
	if m.View().Content == first {
		t.Fatal("j does not scroll the ? page")
	}
	for range 100 {
		m.Update(key("j"))
	}
	if out := ansi.Strip(m.View().Content); !strings.Contains(out, "quit, from the lists") {
		t.Fatalf("the end of the ? page:\n%s", out)
	}
}

// Under an open y/n, ? changes nothing; in a stored run it opens the page and closes back to it.
func TestTUIHelpAroundOtherViews(t *testing.T) {
	m := themeModel(tuiThemeDark, "", false)
	m.Update(key("c"))
	if m.Update(key("?")); m.help || m.confirm == nil {
		t.Fatal("? left the y/n")
	}
	m.confirm = nil
	m.detail = &tuiDetail{run: api.RunInfo{Org: "acme", Run: "f1#1", State: "done"}, loaded: true}
	m.Update(key("?"))
	m.Update(key("esc"))
	if m.help || m.detail == nil {
		t.Fatal("esc on the ? page did not come back to the stored run")
	}
}

func TestTUIKeysKeepTheirMeaning(t *testing.T) {
	press := func(s string) tea.KeyPressMsg {
		for name, code := range map[string]rune{"left": tea.KeyLeft, "right": tea.KeyRight, "up": tea.KeyUp, "down": tea.KeyDown} {
			if s == name {
				return tea.KeyPressMsg{Code: code}
			}
		}
		switch s {
		case "shift+tab":
			return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
		case "ctrl+c":
			return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
		}
		return key(s)
	}
	m := themeModel(tuiThemeDark, "", false)
	for _, c := range []struct {
		key         string
		tab, cursor int
	}{
		{"tab", 1, 0}, {"j", 1, 1}, {"j", 1, 1}, {"k", 1, 0}, {"down", 1, 1}, {"up", 1, 0}, {"l", 2, 0}, {"right", 3, 0},
		{"tab", 0, 0}, {"shift+tab", 3, 0}, {"h", 2, 0}, {"left", 1, 0}, {"4", 3, 0}, {"2", 1, 0}, {"3", 2, 0}, {"1", 0, 0},
	} {
		// update, not Update: arriving on a live run also starts the preview's rest.
		if cmd := m.update(press(c.key)); cmd != nil || m.tab != c.tab || m.cursor != c.cursor {
			t.Fatalf("%s: tab %d cursor %d, want %d %d", c.key, m.tab, m.cursor, c.tab, c.cursor)
		}
	}
	for _, k := range []string{"q", "esc", "ctrl+c"} {
		if _, cmd := m.Update(press(k)); cmd == nil {
			t.Fatalf("%s does not quit", k)
		} else if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%s does not quit", k)
		}
	}
	// A cancel takes Y and N as well; neither confirmation quits on anything but ctrl+c.
	m.Update(key("c"))
	if m.Update(key("N")); m.confirm != nil || m.note != "not cancelled: acme/f1" {
		t.Fatalf("N: %q", m.note)
	}
	m.Update(key("c"))
	if _, cmd := m.Update(key("Y")); cmd == nil || m.confirm != nil {
		t.Fatal("Y does not send the cancel")
	}
	m.tab, m.decide = 2, &tuiDecide{id: "DEC-0007", kind: "merge"}
	if _, cmd := m.Update(key("Y")); cmd != nil || m.decide == nil {
		t.Fatal("Y sent an approval")
	}
	if _, cmd := m.Update(press("ctrl+c")); cmd == nil {
		t.Fatal("ctrl+c does not quit under a y/n")
	}
}
