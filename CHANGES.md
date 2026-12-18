---
id: changes
title: Changes
status: active
version: 204
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- `lucy tui` moves a little: a running run has a spinner for its glyph, ticking only while such a run is on screen, and a flight, run or decision whose state changed at a refresh is highlighted for about a second. `--no-motion` turns both off. This finishes the dashboard's redesign; [the guide](docs/site/using/tui.md) now covers its screens, keys, flags, small terminals and the CLI as the screen-reader path.
- `lucy tui`'s runs view now lists the live runs, then the finished ones, and from 100 columns shows the selected run beside the list. For a live run that is a read-only preview of its session, read only for the run the selection rests on; `enter` still hands the terminal to `lucy attach`. A finished run's stored output is in a scrollable box with the same keys, with the run's facts and flight path beside it from 100 columns.
- `lucy tui` shows a list beside the selected item's detail in the flights, decisions and events views from 100 columns; under 100, `enter` opens the detail and `q` or `esc` goes back. The `y/n` of an approval, an answer or a cancel is now a box, shown whole: while the terminal is too small for it, `y` sends nothing.
- `lucy tui` has a new layout. A header counts what needs you and what is live, over a tab bar. The lists are tables with column titles that drop columns under 100 and under 60 columns, and under 12 rows the tab bar goes. Flights show runway, posture and cost, and under the list the selected flight's goal and its path to takeoff, drawn from its state (a grounded flight shows no position, since none is recorded). Confirmations wrap instead of being cut off.
- `lucy tui` has a new look and a key page. Colours are neon violet and pink, in a dark or light version after the terminal's background; `--theme dark|light|mono` picks one, and `NO_COLOR` set to any non-empty value turns colour off. Every flight, run and decision state is a glyph and its word, with `--ascii` for plain characters. `?` lists every key, and the footer is drawn from the same keymap; every earlier key does what it did. The decisions view now shows each decision's state, and a finished run's title shows its state as a glyph and word.
