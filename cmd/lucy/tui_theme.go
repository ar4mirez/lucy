package main

import (
	"image/color"
	"strings"

	"charm.land/bubbles/v2/help"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

// The dashboard's colours, all of them, as named roles with a value for a dark and for a light
// background: neon violet and pink. A view names a role, never a colour, and no state is told by
// colour alone.

// The values --theme takes; auto asks the terminal for its background, and is dark until it answers.
const (
	tuiThemeAuto  = "auto"
	tuiThemeDark  = "dark"
	tuiThemeLight = "light"
	tuiThemeMono  = "mono"
)

type tuiRole struct{ dark, light string }

var (
	tuiAccent   = tuiRole{"#b48cff", "#6d28d9"} // violet: the active tab, keys, the selection mark
	tuiPink     = tuiRole{"#ff7ac6", "#be185d"} // the title, and work in the air
	tuiMuted    = tuiRole{"#7f879b", "#5d6478"}
	tuiOK       = tuiRole{"#46c46a", "#17712f"}
	tuiAmber    = tuiRole{"#f0b43c", "#8a5a00"} // waits on the owner
	tuiBad      = tuiRole{"#ff6b6b", "#b3261e"}
	tuiInfo     = tuiRole{"#58b6ff", "#0a66c2"}
	tuiSelectBg = tuiRole{"#2b2440", "#e8ddfb"}
	tuiSelectFg = tuiRole{"#ffffff", "#000000"}
	tuiLitBg    = tuiRole{"#4a1f3d", "#fbd5e8"} // behind a row that just changed
	tuiOnAccent = tuiRole{"#140c26", "#ffffff"}
)

// tuiBrand is the program's name, one colour a letter, violet to pink.
var tuiBrand = [4]tuiRole{{"#8f6bff", "#5b21b6"}, {"#b66cf0", "#7e22ce"}, {"#e06bd3", "#a21caf"}, {"#ff6fae", "#be185d"}}

// tuiTheme is the styles of one background, or of no colour at all.
type tuiTheme struct {
	dark, mono, ascii bool

	title, active, selected, mark, dim, warn, bad lipgloss.Style
	ok, info, live, muted, key, lit               lipgloss.Style
}

// newTUITheme builds the styles. mono keeps bold, faint and reverse, so the selection still shows.
func newTUITheme(dark, mono, ascii bool) tuiTheme {
	t := tuiTheme{dark: dark, mono: mono, ascii: ascii}
	plain := lipgloss.NewStyle()
	t.title, t.active, t.selected = plain.Bold(true), plain.Bold(true).Reverse(true), plain.Reverse(true)
	t.lit = plain.Bold(true).Underline(true)
	t.mark, t.dim, t.warn, t.bad = plain.Bold(true), plain.Faint(true), plain.Bold(true), plain.Bold(true)
	t.ok, t.info, t.live, t.muted, t.key = plain, plain, plain.Bold(true), plain.Faint(true), plain.Bold(true)
	if mono {
		return t
	}
	c := func(r tuiRole) color.Color {
		if dark {
			return lipgloss.Color(r.dark)
		}
		return lipgloss.Color(r.light)
	}
	t.title = t.title.Foreground(c(tuiPink))
	t.active = plain.Bold(true).Foreground(c(tuiOnAccent)).Background(c(tuiAccent))
	t.selected = plain.Bold(true).Foreground(c(tuiSelectFg)).Background(c(tuiSelectBg))
	t.lit = plain.Bold(true).Foreground(c(tuiSelectFg)).Background(c(tuiLitBg))
	t.mark = t.mark.Foreground(c(tuiAccent))
	t.dim = plain.Foreground(c(tuiMuted))
	t.muted = t.dim
	t.warn = t.warn.Foreground(c(tuiAmber))
	t.bad = t.bad.Foreground(c(tuiBad))
	t.ok = t.ok.Foreground(c(tuiOK))
	t.info = t.info.Foreground(c(tuiInfo))
	t.live = t.live.Foreground(c(tuiPink))
	t.key = t.key.Foreground(c(tuiAccent))
	return t
}

// tuiThemeFor is the theme --theme and NO_COLOR ask for, before the terminal has said what its
// background is. NO_COLOR, set to anything but the empty string, wins over --theme.
func tuiThemeFor(mode, noColor string, ascii bool) tuiTheme {
	return newTUITheme(mode != tuiThemeLight, mode == tuiThemeMono || noColor != "", ascii)
}

// tuiColorProfile is the profile to force when NO_COLOR is set: what the terminal can do, without
// colour. colorprofile reads NO_COLOR as a boolean, so it keeps colour for NO_COLOR=yes.
func tuiColorProfile(detected colorprofile.Profile) colorprofile.Profile {
	return min(detected, colorprofile.ASCII)
}

func (t tuiTheme) ellipsis() string {
	if t.ascii {
		return "..."
	}
	return "…"
}

func (t tuiTheme) separator() string {
	if t.ascii {
		return " | "
	}
	return " · "
}

// marker stands before the selected line, two columns wide like the indent of the others.
func (t tuiTheme) marker() string {
	if t.ascii {
		return t.mark.Render(">") + " "
	}
	return t.mark.Render("▌") + " "
}

// brand is the header's mark and name.
func (t tuiTheme) brand() string {
	bar := "▌"
	if t.ascii {
		bar = "|"
	}
	out := t.mark.Render(bar)
	for i, r := range "lucy" {
		style := t.title
		if !t.mono {
			hex := tuiBrand[i].light
			if t.dark {
				hex = tuiBrand[i].dark
			}
			style = style.Foreground(lipgloss.Color(hex))
		}
		out += style.Render(string(r))
	}
	return out
}

// rule is a faint line across width columns.
func (t tuiTheme) rule(width int) string {
	line := "─"
	if t.ascii {
		line = "-"
	}
	return t.dim.Render(strings.Repeat(line, max(width, 0)))
}

// helpView is the bubbles help model in this theme's colours; width 0 is unbounded.
func (t tuiTheme) helpView(width int) help.Model {
	h := help.New()
	h.ShortSeparator, h.Ellipsis = "  ", t.ellipsis()
	h.Styles = help.Styles{Ellipsis: t.dim, ShortKey: t.key, ShortDesc: t.dim, ShortSeparator: t.dim,
		FullKey: t.key, FullDesc: t.dim, FullSeparator: t.dim}
	h.SetWidth(width)
	return h
}
