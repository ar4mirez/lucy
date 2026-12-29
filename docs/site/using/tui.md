---
id: site-using-tui
title: The dashboard
status: active
version: 9
owner: ar4mirez
requirements: []
---

# The dashboard

```sh
lucy tui
```

It needs the daemon running. In the decisions view you can approve a held merge and answer a
question with one of its offered options, and cancel a flight; everything else you do from the CLI.

## Options

| Flag | Does |
|---|---|
| `--theme dark\|light\|mono` | Picks the colours ([below](#colours-and-characters)) |
| `--ascii` | Draws every mark in plain characters |
| `--no-motion` | No spinner and no changed-row highlight ([below](#motion)) |
| `--socket <path>` | Talks to the daemon on another socket |

## Views

| Key | View | Shows |
|---|---|---|
| `1` | Flights | Each task, its state and cost |
| `2` | Runs | Each attempt at a task |
| `3` | Decisions | What waits on you |
| `4` | Events | The log as it happens |
| `5` | Resources | Limits, usage and dispatch decisions, only with a [resource policy](https://github.com/ar4mirez/lucy/blob/main/docs/tech/resource-policy.md) |

## Keys

| Key | Does |
|---|---|
| `1` to `4` (`5` with a resource policy), `Tab`, `Shift+Tab`, `←` `→`, `h` `l` | Switch view |
| `↑` `↓`, `j` `k` | Move the selection |
| `c` | Flights and runs views: cancel the selected flight, after `y` |
| `r` | Refresh now |
| `Enter` | Runs view: attach to a live run, or open a finished one. Other views under 100 columns: open the detail |
| `a` | Decisions view: approve the selected merge, or answer the selected question |
| `?` | Show every key; `?`, `q` or `Esc` closes it |
| `q`, `Esc`, `Ctrl-C` | Back, or quit |

The footer lists the keys that act on what is selected.

## Screen

The header shows this binary's version and the daemon's, how many decisions need you and how many
runs are live. Under it are each org's counts, any warning, and the tab bar.

At 110 columns, on the flights view (invented names and numbers):

```text
▌lucy tui 1.2.3 (daemon 1.2.3)                                                          ● 1 need you  ▶ 1 live
acme: 3 flights, 1 live runs
 [1] flights (3)  [2] runs (3)  [3] decisions (1)  [4] events
╭─ Flights ───────────────────────────────────────────╮ ╭─ Flight ───────────────────────────────────────────╮
│   FLIGHT          STATE        COST                 │ │ acme/rate-limit  ‖ holding                         │
│ ▌ acme/rate-limit ‖ holding    $0.91                │ │ Limit login attempts per account                   │
│   acme/fix-login  ▶ flying     $0.42                │ │                                                    │
│   acme/docs-tour  ✓ takeoff    $0.18                │ │ ●━━━━━━━━━●━━━━━━━━━●━━━━━━━━━‖┄┄┄┄┄┄┄┄┄○          │
│                                                     │ │ dispatch  fly       review    hold      takeoff    │
│                                                     │ │ holding: waits on your approval                    │
│                                                     │ │                                                    │
│                                                     │ │ runway   api                                       │
│                                                     │ │ shape    ship                                      │
│                                                     │ │ posture  owner                                     │
│                                                     │ │ ready    -                                         │
│                                                     │ │ runs     1                                         │
│                                                     │ │ cost     $0.91                                     │
│                                                     │ │                                                    │
│                                                     │ │ latest run                                         │
│                                                     │ │ rate-limit#1  ✓ done  container                    │
│                                                     │ │ pull     PR #14                                    │
│                                                     │ │                                                    │
│                                                     │ │                                                    │
╰─────────────────────────────────────────────────────╯ ╰────────────────────────────────────────────────────╯
c cancel flight  ? help  tab/1-4 view  j/k move  r refresh  q quit
```

At 72 columns there is one pane, with the selected flight's path under the list:

```text
▌lucy tui 1.2.3 (daemon 1.2.3)                    ● 1 need you  ▶ 1 live
acme: 3 flights, 1 live runs
 [1] flights (3)  [2] runs (3)  [3] decisions (1)  [4] events
────────────────────────────────────────────────────────────────────────
  FLIGHT          STATE        READY   RUNS COST
▌ acme/rate-limit ‖ holding    -       1    $0.91
  acme/fix-login  ▶ flying     -       2    $0.42
  acme/docs-tour  ✓ takeoff    -       1    $0.18
────────────────────────────────────────────────────────────────────────
  acme/rate-limit  ‖ holding  Limit login attempts per account
  ●━━━━━━━━━━━━━●━━━━━━━━━━━━━●━━━━━━━━━━━━━‖┄┄┄┄┄┄┄┄┄┄┄┄┄○
  dispatch      fly           review        hold          takeoff
  holding: waits on your approval

enter details  c cancel flight  ? help  tab/1-4 view  j/k move …
```

Each view is a table. From 100 columns, every view also shows the selected item's detail on the
right. Under 100 columns there is one pane: in the Flights, Decisions and Events views `Enter` opens
the detail, `j` `k` scroll it, and `q` or `Esc` go back. The Runs view lists the live runs first,
then the finished ones.

A narrower list shows fewer columns (with two panes, the list's width counts, and the detail shows
the rest):

| View | List 100 columns and up | 60 to 99 | Under 60 |
|---|---|---|---|
| Flights | name, state, ready, runway, posture, runs, cost, goal | name, state, ready, runs, cost | name, state, cost |
| Runs | run, state, where, last activity, result | the same | run, state, last activity |
| Decisions | id, state, kind, scope, summary | id, state, scope, summary | id, state, scope |
| Events | seq, time, type, stream, actor | seq, time, type, stream | time, type, stream |

A tab bar that does not fit keeps the other views' numbers only. Under 12 rows there is no tab bar:
the header names the view. Under 60 columns the header drops the versions. Text that does not fit is
cut and marked with `…`, except a confirmation, which shows whole or not at all.

### Flight path

The flight's detail, and under 100 columns the space under the flights list, show the selected
flight's goal and its path, `dispatch`, `fly`, `review`,
`hold`, `takeoff` for a ship flight and `dispatch`, `fly`, `report` for a research flight, with the
step its state puts it on. It is drawn from the state alone:

- A `grounded` flight has every step open: where it stopped is not recorded.
- An `outside` flight was merged outside lucy, so no step is filled.
- A `takeoff` flight leaves `hold` open, since it need not have held.

Under the list, the path is hidden when the terminal is too short for it and the list, and while a
confirmation is open.

## Colours and characters

The dashboard is violet and pink, in a dark or a light version after your terminal's background;
it stays dark if the terminal does not say.

| Setting | Does |
|---|---|
| `--theme dark` or `--theme light` | Picks the version instead of asking the terminal |
| `--theme mono` | No colour; bold, underline and reverse video stay |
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
| `handoff` | `↷` | `~` |
| `open` (a decision) | `●` | `*` |

## Motion

Two things move, and nothing else:

- A run a Pilot is working has a spinner in place of its `▶`, wherever its state is shown. A queued
  run, or one that is asking, stays still. The spinner ticks only while such a run is on the screen,
  so otherwise the screen is redrawn only when it is read again or you press a key.
- A flight, run or decision whose state changed at a refresh is highlighted for about a second.

`--no-motion` turns both off. `--theme mono` and `NO_COLOR` keep them, the highlight in bold and
underline.

## Screen readers

Use the CLI: it is the screen-reader path, since the dashboard redraws the whole screen and draws
boxes. `lucy flights`, `lucy events`, `lucy decisions` and `lucy questions` print the same facts as
plain text, `lucy attach` streams a run line by line, and `lucy approve`, `lucy answer` and
`lucy cancel` do what the dashboard's keys do.

## Acting on a decision

Select it in the decisions view and press `a`. The footer lists the key only when the selected
decision can be settled here. The question appears in a box. Nothing is sent until you press `y`;
`n`, `q` or `Esc` drops it. While the terminal is too small to show the whole box, `y` does
nothing. The same holds for cancelling a flight.

- A **held merge** is approved, as `lucy approve` does. One that is waiting on lucy, because its
  head has no proof, cannot be approved: the pane says why and names `lucy refresh`.
- A **question** shows its text and the options the Pilot offered. Press the option's number, then
  `y`; the option is sent as your answer, as `lucy answer` does.

A question with no options, or with several questions at once, is answered with
`lucy answer <flight> <answer>`. Other decisions are settled from the CLI; `lucy decisions` names
the command. If the decision changes or closes before you confirm, nothing is sent.

## Previewing a live run

From 100 columns, rest the selection on a live run and the pane beside the list shows the latest of
its session as it happens, with its question if it is asking. It is view only and reads only that
run. `Enter` still hands the whole terminal to `lucy attach`. If the preview cannot be read it says
why; `r` tries again.

## Opening a run

- A **live** run (queued or running) opens `lucy attach`, view only. Leave with `q`, `Esc` or
  `Ctrl-C`. The run is not affected.
- A **finished** run opens its stored output. Scroll with `j` `k`, `PgUp` `PgDn`, `g` and `G`;
  `r` reloads. From 100 columns the run's tokens, cost and flight path are beside it.

To type into a live run, use `lucy attach --input 'acme/greeting#1'`.
