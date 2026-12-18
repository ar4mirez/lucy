---
id: changes
title: Changes
status: active
version: 199
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- `lucy tui` has a new look and a key page. Colours are neon violet and pink, in a dark or light version after the terminal's background; `--theme dark|light|mono` picks one, and `NO_COLOR` set to any non-empty value turns colour off. Every flight, run and decision state is a glyph and its word, with `--ascii` for plain characters. `?` lists every key, and the footer is drawn from the same keymap; every earlier key does what it did. The decisions view now shows each decision's state, and a finished run's title shows its state as a glyph and word.
- `lucy tui` can cancel a flight. `c` on a flight in the flights view, or on a run in the runs view, asks `y/n` and then cancels the flight with `flights.cancel`, the call `lucy cancel` and the MCP `cancel` tool make; from the runs view it names the run, so a run that is no longer the flight's current one cancels nothing. The footer lists the key. A flight the dashboard shows as finished (`grounded`, `takeoff`, `outside`, `reported`, `pushed`), in review or holding, or not flown by the Tower is refused with a message saying why, and nothing is sent; a refusal from the daemon, for a flight that changed since the last refresh, is shown the same way.
- `lucy tui` can act on a decision. In the decisions view, `a` approves a held merge, as `lucy approve` does, or lists the options a Pilot's question offered and answers with the picked one, as `lucy answer` does; nothing is sent until `y`. A question with no offered options, or with several questions at once, and other kinds of decision stay with the CLI.
