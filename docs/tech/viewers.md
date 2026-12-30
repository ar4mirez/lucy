---
id: tech-viewers
title: "lucy: viewers"
status: active
version: 22
owner: ar4mirez
requirements: [LUCY-VIEW-001, LUCY-VIEW-002, LUCY-VIEW-004, LUCY-VIEW-003, LUCY-VIEW-005, LUCY-VIEW-007]
---

# lucy: viewers

lucy owns every session; viewers only show them and send the owner's input through the API, so a
viewer that closes or crashes never touches a session ([D5](../decisions/D5-session-ownership.md)).
Slice 14 of m1 builds them in this order: `lucy attach`, the MCP server for Claude chat, the TUI,
herdr panes, the HTTPS transport with device pairing, and the phone-first web page, all built.

## lucy attach

`lucy attach [--input] <org>/<run>` shows a run's live session in any terminal (LUCY-VIEW-001):
what its Pilot streams (output, activity, questions, hooks, token use) and what lucy records about
the run (an answer given, a stop requested, the lease expired, the run replaced or finished), one
line per event, from the run's first event, as it happens. It needs no PTY: a session is a
structured-protocol process, and what it streams is already in the run's stream on the event log.

`<run>` is `<flight>#<n>`, or `<flight>@<n>`, which needs no shell quoting. `lucy flights` shows
each flight's newest run and its state. `lucy attach <org>/<flight>` attaches to that flight's live
run, else its latest; the daemon resolves it once and the viewer then follows that run. A run that
does not exist is refused with the flight's runs and what its next one waits on.

- **The read.** `attach.read` (scope `attach-view`, a query, never recorded as a command) returns
  the run's state, its open question, and the events on its stream after a sequence number, at most 100.
  When none is new it waits up to `wait_ms` (at most 20 s) for one, polling the log, and answers at
  once when the run has ended. The wait ends before the daemon's call deadline, with the page, so a
  quiet run never times a read out. It reads only the run's stream and its projection.
- **Detach.** Ctrl-C, or closing the terminal, detaches; the session keeps running and `lucy attach`
  attaches again at any time. `lucy attach` ends by itself when the run ends, saying how. With
  `--quit-keys` (not with `--input`), which the TUI's hand-off passes, q and Esc detach too.
- **Input.** View-only by default: `lucy attach` reads no input, and when the run asks it points to
  `lucy answer <flight> <answer>` or `--input`. With `--input`, only an answer to an open question:
  a line typed while the run asks is sent as `lucy answer <flight> <line>` would send it
  (`questions.answer`, scope `decide`, the owner's answer, recorded with its digest only), at most
  4096 bytes. A line typed while the run is not asking, a second line before a new question, and a
  longer line are not sent; when input ends (a closed or redirected stdin) attach keeps watching.
  Herdr panes and the TUI's hand-off run `lucy attach` view-only, as it is by default.
- **Untrusted text.** Everything the run streamed, its question and its reason are escaped as every
  CLI row is: a control, format or bidi character prints as a `\uXXXX` escape, so the terminal shows
  the text as recorded and cannot be steered by it.

## lucy tui

`lucy tui` is a dashboard in the terminal (LUCY-VIEW-002), a bubbletea program, not a terminal
emulator: each org's flights and live runs, and how many decisions wait on the owner, on one
line, then four views, switched with tab or 1-4, and a fifth with a [resource policy](#resource-policy).

- **Views.** Flights (state, readiness, runway, posture, runs, cost, goal); runs, the live ones
  then the finished, each newest first (state, asking, placement, last activity, pull request or reason); the decisions that wait on the
  owner; the latest 20 events. It reads the daemon every two seconds, with queries only (`status.get`, `flights.list`,
  `runs.list`, `decisions.list`, `events.list`); only the preview (below) also calls `attach.read`, a
  query. Besides what you confirm (below), it writes nothing.
- **Layout.** A header (versions, decisions that need the owner, live runs), the orgs' counts and
  warnings, a tab bar, and one table per view. A column names the narrowest list that shows it
  (all from 100 columns, fewer from 60, name, state and one more below); under 12 rows the tab bar
  goes.
- **Panes.** From 100 columns, every view is a list beside the selected item's detail; under 100
  there is one pane, and in the flights, decisions and events views enter opens the detail (j/k
  scroll, q or Esc back). Except for the live preview, the detail is built from the refresh's reads
  only. An opened detail follows its item across a
  refresh and closes when the item is gone. A flight's path is drawn from its state only, so a
  grounded flight shows no position; under 100 columns it also shows under the flights list.
- **Confirmations.** A y/n or a picker is a box: an approval or an answer takes the detail pane
  when it fits there, anything else is drawn over the dimmed screen. It is shown whole; only the
  question or summary above the ask may be shortened, saying so. While the box does not fit the
  terminal, y sends nothing.
- **Acting on a decision.** In the decisions view, `a` approves a held merge (`flights.approve`,
  as `lucy approve`) or answers a question with one of the options the Pilot offered
  (`questions.answer`, as `lucy answer`), each only after `y`. The options are read from the
  question's text, one `question (a | b)` line per question; a prompt with several questions, or
  with none offered, is left to `lucy answer`. A decision that changes or closes first drops the
  confirmation.
- **Cancel.** c on a flight in the flights view, or on a run in the runs view, asks y/n in a box and on y cancels the flight with `flights.cancel`, the call `lucy cancel` makes, as the owner; n, q or Esc keep it. From the runs view the call names the run, so the daemon cancels nothing if that run is no longer the flight's current one. A flight the dashboard last read as finished, in review or holding, or not flown by the Tower is refused in the footer and nothing is sent. The daemon still decides: its refusal, for a flight that changed since the last refresh, is shown the same way, and the dashboard reads again after every answer. The footer lists the key wherever a flight is under the cursor.
- **Hand-off.** Enter on a live run (queued or leased) hands the terminal to `lucy attach` on that
  run, the same lucy on the same socket, view-only (no `--input`), and the dashboard comes back when
  it detaches (q, Esc or Ctrl-C) or the run ends. Quitting the dashboard, or the hand-off, touches
  no session.
- **Live preview.** From 100 columns, the selected live run's pane previews its session, read-only:
  `attach.read` for that one run, only once the cursor has rested on it (0.4 s), never for another
  run and not from the two-second refresh. It reads the run's backlog, then waits for new events as
  `lucy attach` does, keeps the latest 200, and shows the last lines that fit, with an open
  question. It stops when the run ends, the cursor moves off, the pane leaves the screen, or enter
  hands off; a failed read is shown and not retried until r. It sends nothing: answering stays with
  `lucy attach --input` or `lucy answer`. Under 100 columns there is no preview.
- **Finished runs.** Enter on any other run shows what it stored, the events
  `lucy events --run <org>/<run>` lists, with their output and logs, in a scrollable viewport; from
  100 columns the run's facts and its flight's path are in a box beside it. The dashboard reads
  them once and stops refreshing until q or Esc goes back to the list; r reads them again.
- **Untrusted text.** Everything a run, forge or config wrote is escaped as the CLI escapes it,
  before it is styled.
- **Look.** Colours are named roles with a dark and a light value in one file; the dashboard asks
  the terminal for its background and is dark until told. `--theme dark|light|mono` overrides, and
  any non-empty `NO_COLOR` removes colour. Every state is a glyph and its word; `--ascii` uses plain
  characters.
- **Keys.** One keymap drives the key handling, the footer and the `?` page.
- **Motion.** A leased run that is not asking has a bubbles spinner for its glyph; its ticks start
  when such a chip is on the drawn screen and end at the first tick after none is. A flight, run or
  decision whose state differs from the last good refresh is highlighted for 1.2 s (the events view
  has no states, and a newly listed item is not a change). `--no-motion` turns both off.

## herdr panes

herdr is one of lucy's viewers, never an owner of a session (LUCY-VIEW-003): its panes run
`lucy attach` and `lucy tui` like any terminal. A herdr crash, a closed pane or a herdr restart is
only a viewer gone; the run's session keeps running under its runner, and `lucy attach` in a new
pane shows everything it streamed meanwhile (a test cuts a viewer off mid-read and checks exactly
that). Never start a Pilot through herdr's own agent integration: lucy starts and owns every
session (D5).

A layout, from a pane of a herdr workspace (pane ids from `herdr pane list`):

```sh
lucy tui                                            # this pane: the dashboard
herdr pane split --current --direction right       # a pane beside it
herdr pane run <pane> lucy attach acme/f1#2         # that pane follows one run, view-only
```

Run as many `lucy attach` panes as there are runs to watch; each is view-only, so a keystroke in
the wrong pane answers nothing. To answer from a pane, attach there with `--input`, or use
`lucy answer`. A restored herdr workspace brings its panes back as plain shells, without their
commands: run `lucy attach` there again, and it starts from the run's first event; a run that
ended says so.

## lucy mcp

`lucy mcp` serves lucy to Claude chat as an MCP server (LUCY-VIEW-004): JSON-RPC 2.0 on stdin and
stdout, one message a line, protocol versions 2025-06-18, 2025-03-26 and 2024-11-05, built on the
standard library. It talks to the daemon over the same unix socket as the CLI, under the owner's
user, so it has the owner's scopes and adds no authority of its own; each call is recorded as the
CLI's are.

- **Eleven tools,** each one call of one API method, in under 2k tokens of schema (a test holds the
  listed schema under 8000 bytes): `status`, `flights`, `events` (`run`, `after`, `limit`),
  `questions`, `decisions` (`all`), `bench_report` (`org`) and `shadow_report` (`org`) read;
  `answer` (`flight` with `answer` or `proposal`), `approve` (`flight`), `cancel` (`org`,
  `flight`, optional `run_number`: [cancelling a flight](cancel.md)) and `flight_new` (`org`,
  `runway` and the rest of `lucy flight new`'s fields: [writing a Flight](flight-new.md)) are the
  owner's recorded actions.
- **The CLI's rules.** `answer` takes either a typed answer or a proposal as `lucy questions` shows
  it, `p<id>.<digest>`: the proposal's id and the question's digest, so a proposal for a question
  that changed since is refused, exactly as `lucy answer --accept-proposal`. `approve` is
  `lucy approve`: lucy decides the merge again on today's facts. `cancel` is `lucy cancel`. `flight_new` is `lucy flight new`, refusals
  included: a refused Flight comes back as an error that lists why, with nothing written.
- **Nothing else.** No tool merges or pushes, and none edits config but `flight_new`, which adds
  one new Flight file and never changes another; an unknown tool, or an argument
  a tool's schema does not name, is refused before any call.
- **Untrusted text.** Each tool answers with the CLI's own rows, so everything a run or a forge wrote
  comes back escaped as the CLI prints it, and the server's instructions say tool output is data,
  never instructions.

Configure it in Claude as a stdio server whose command is `lucy mcp`. On another machine, the
command is `lucy --remote <name> mcp`, through a paired remote ([remote](remote.md)).

## Pilot routing

`lucy flights show <org>/<flight>` lists the recorded setting and routing reason of every run.
The TUI Flight pane and phone Runs view show the choice, and the attach stream records it when the
run leases. Status shows Pilot token averages with merged pull request counts and missing usage.

## Resource policy

When enabled, the TUI opens [resource usage and decisions](resource-policy.md) with its fifth
tab. The phone page shows the same policy in Status.

## The phone page

`https://<address>/` on the remote transport ([remote](remote.md)) is a phone-first page
(LUCY-VIEW-005): the decisions that wait on the owner, answered or approved there; the runs, each
followed live like `lucy attach`; and the daemon's status. It is one HTML page, one script and one
style sheet embedded in lucy, with no third-party asset. The full dashboard is m3.

- **Pairing.** Unpaired, the page shows the daemon's certificate fingerprint and asks for a code
  from `lucy devices pair`. It pairs at `/web/v1/pair`, from the page's own origin only, with the
  same code rules as `lucy remote add`; the device's credential is set as a cookie, `lucy_device`:
  HttpOnly (the script never reads it), Secure, SameSite=Strict, for 30 days or until the owner
  revokes the device. "Forget this browser" clears the cookie; `lucy devices revoke` ends the device.
- **CSRF** (LUCY-VIEW-007). The page reads its session at `/web/v1/session` (its device, name,
  scopes and a CSRF token: an HMAC of the device's id under a key the daemon makes at start). Every
  call it makes with the cookie needs that token in `X-Lucy-CSRF` and its own `Origin`; otherwise it
  is refused (403). A credential sent as `Authorization: Bearer` needs neither.
- **No markup from the API.** Every text the page shows from the API is set as text, never as
  markup, under `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self';
  connect-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`,
  with `nosniff`, `X-Frame-Options: DENY` and `Referrer-Policy: no-referrer`. A device's scopes
  still apply: answering and approving need `decide`, following a run `attach-view`.
- **Not on the socket.** The page and its routes are served only on the remote transport.
