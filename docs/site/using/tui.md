---
id: site-using-tui
title: The dashboard
status: active
version: 3
owner: ar4mirez
requirements: []
---

# The dashboard

```sh
lucy tui
```

It needs the daemon running. In the decisions view you can approve a held merge and answer a
question with one of its offered options, and cancel a flight; everything else you do from the CLI.

## Views

| Key | View | Shows |
|---|---|---|
| `1` | Flights | Each task, its state and cost |
| `2` | Runs | Each attempt at a task |
| `3` | Decisions | What waits on you |
| `4` | Events | The log as it happens |

## Keys

| Key | Does |
|---|---|
| `1` to `4`, `Tab`, `Shift+Tab`, `←` `→`, `h` `l` | Switch view |
| `↑` `↓`, `j` `k` | Move the selection |
| `c` | Flights and runs views: cancel the selected flight, after `y` |
| `r` | Refresh now |
| `Enter` | Open the selected run |
| `a` | Decisions view: approve the selected merge, or answer the selected question |
| `?` | Show every key; `?`, `q` or `Esc` closes it |
| `q`, `Esc`, `Ctrl-C` | Back, or quit |

The footer lists the keys that act on what is selected.

## Colours and characters

The dashboard is violet and pink, in a dark or a light version after your terminal's background;
it stays dark if the terminal does not say.

| Setting | Does |
|---|---|
| `--theme dark` or `--theme light` | Picks the version instead of asking the terminal |
| `--theme mono` | No colour; bold and reverse video stay |
| `NO_COLOR` set to any non-empty value | No colour, whatever `--theme` says |
| `--ascii` | Plain characters for the state glyphs and the other marks |

Every state is a glyph and its word, so none is told by colour alone:

| State | Glyph | `--ascii` |
|---|---|---|
| `dispatched`, `queued` | `○` | `o` |
| `flying`, `leased` | `▶` | `>` |
| `asking`, `leased, asking` | `?` | `?` |
| `review` | `◐` | `~` |
| `holding` | `‖` | `=` |
| `takeoff`, `reported`, `done` | `✓` | `+` |
| `outside`, `pushed` | `↗`, `↑` | `^` |
| `grounded`, `stopped` | `■` | `x`, `-` |
| `failed` | `✗` | `x` |
| `lost` | `◌` | `%` |
| `needs_owner` | `!` | `!` |
| `open` (a decision) | `●` | `*` |

`lucy flights`, `lucy events` and `lucy decisions` print the same facts as plain text, for a screen
reader.

## Acting on a decision

Select it in the decisions view and press `a`. The footer lists the key only when the selected
decision can be settled here. Nothing is sent until you press `y`; `n`, `q` or `Esc` drops it.

- A **held merge** is approved, as `lucy approve` does.
- A **question** shows its text and the options the Pilot offered. Press the option's number, then
  `y`; the option is sent as your answer, as `lucy answer` does.

A question with no options, or with several questions at once, is answered with
`lucy answer <flight> <answer>`. Other decisions are settled from the CLI; `lucy decisions` names
the command. If the decision changes or closes before you confirm, nothing is sent.

## Opening a run

- A **live** run (queued or running) opens `lucy attach`, view only. Leave with `q`, `Esc` or
  `Ctrl-C`. The run is not affected.
- A **finished** run opens its stored output. Scroll with `j` `k`, `PgUp` `PgDn`, `g` and `G`;
  `r` reloads.

To type into a live run, use `lucy attach --input 'acme/greeting#1'`.
