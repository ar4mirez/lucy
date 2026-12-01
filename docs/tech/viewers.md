---
id: tech-viewers
title: "lucy: viewers"
status: active
version: 3
owner: ar4mirez
requirements: [LUCY-VIEW-001]
---

# lucy: viewers

lucy owns every session; viewers only show them and send the owner's input through the API, so a
viewer that closes or crashes never touches a session ([D5](../decisions/D5-session-ownership.md)).
Slice 14 of m1 builds them in this order: `lucy attach`, the MCP server for Claude chat, the TUI,
herdr panes, the HTTPS transport with device pairing, and the phone-first web page.

## lucy attach

`lucy attach [--input] <org>/<run>` shows a run's live session in any terminal (LUCY-VIEW-001):
what its Pilot streams (output, activity, questions, hooks, token use) and what lucy records about
the run (an answer given, a stop requested, the lease expired, the run replaced or finished), one
line per event, from the run's first event, as it happens. It needs no PTY: a session is a
structured-protocol process, and what it streams is already in the run's stream on the event log.

- **The read.** `attach.read` (scope `attach-view`, a query, never recorded as a command) returns
  the run's state, its open question, and the events on its stream after a sequence number, at most 100.
  When none is new it waits up to `wait_ms` (at most 20 s) for one, polling the log, and answers at
  once when the run has ended. The wait ends before the daemon's call deadline, with the page, so a
  quiet run never times a read out. It reads only the run's stream and its projection.
- **Detach.** Ctrl-C, or closing the terminal, detaches; the session keeps running and `lucy attach`
  attaches again at any time. `lucy attach` ends by itself when the run ends, saying how.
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
