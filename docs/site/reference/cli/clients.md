---
id: site-cli-clients
title: Sessions and remote devices
status: active
version: 4
owner: ar4mirez
requirements: []
generated: true
---

# Sessions and remote devices

Usage captured from lucy {{ lucy_release }}. See the [release limits](../../limitations.md) before
using these commands.

## lucy attach

```text
Usage:
  lucy attach [--socket <path>] [--input | --quit-keys] <org>/<run>

Shows a run's live session (LUCY-VIEW-001): what its Pilot streams (output, activity, questions)
and what lucy records about the run, as it happens, in any terminal. The session belongs to lucy,
not to the viewer: Ctrl-C (or closing the terminal) detaches and the session keeps
running; attach again at any time. Everything the run streams is untrusted and printed escaped, one
line per event, from the run's first event. lucy attach ends when the run ends.

It only watches and reads no input, unless --input is given. With --input, when the run asks a
question, a line typed and ended with Enter answers it, as `lucy answer` would: the owner's
answer, recorded with its digest only, at most 4096 bytes. Nothing else typed is sent.

  --input       answer the run's open question with a typed line
  --quit-keys   q or Esc detach too, as lucy tui's hand-off asks; nothing typed is sent
```

## lucy mcp

```text
Usage:
  lucy mcp [--socket <path>]

Serves lucy to Claude chat as an MCP server (LUCY-VIEW-004) on stdin and stdout, over the daemon's
socket. Eleven tools, each one call of lucy's API, read-mostly: status, flights, events, questions,
decisions, bench_report and shadow_report read; answer, approve, cancel and flight_new are the
owner's recorded actions, with the same scopes and rules as lucy answer, lucy approve, lucy cancel
and lucy flight new, and an accepted proposal must name the question's digest. No tool merges or
pushes; only flight_new writes config: one new Flight file, never over another. Every text a run or the
forge wrote comes back escaped, as untrusted data. Configure it as a stdio server running
`lucy mcp` under your own user.
```

## lucy tui

```text
Usage:
  lucy tui [--socket <path>]

A dashboard of lucy in the terminal (LUCY-VIEW-002): each org's flights, its runs and their
sessions, the decisions that wait on you, and the latest events, refreshed every two seconds. It
only reads: answering and approving stay with lucy answer and lucy approve. Enter on a live run
hands the terminal to lucy attach, view-only, and comes back when you detach (q, Esc or Ctrl-C) or
the run ends. Enter on a finished run shows what it stored, the events lucy events --run lists.
Closing it touches no session.

Keys: tab or 1-4 switch view, up/down or j/k move, enter open the run, r refresh, q or esc quit.
In a finished run: up/down or j/k, pgup/pgdn and g/G scroll, r reload, q or esc back.
```

## lucy devices

```text
Usage:
  lucy devices ls [--socket <path>]
  lucy devices pair [--socket <path>] --name <name> [--scopes <s,s>]
  lucy devices revoke [--socket <path>] <id>

The devices paired with lucy's remote transport (LUCY-VIEW-006): each one's id, name and scopes,
and whether you revoked it. A device's credential is kept only as its SHA-256 and is never shown
again; revoking a device stops its credential working at once, on every call, and is recorded.
A device never holds the admin scope, so only you, on this machine, list or revoke devices.

The remote transport is off until config.toml names its addresses, loopback or tailnet only:

  [remote]
  listen = "127.0.0.1:7443, 100.101.102.103:7443"

lucy status shows where it listens and the fingerprint of its certificate, which a device pins.
lucy devices pair offers a one-time code that pairs one device (see lucy devices pair --help);
lucy devices ls shows each device's pairing time and when it last called the API, to the hour.
```

## lucy devices ls

Shows the same help as [`lucy devices`](#lucy-devices).

## lucy devices pair

```text
Usage:
  lucy devices pair [--socket <path>] --name <name> [--scopes read,decide,attach-view]

Offers a one-time code that pairs one device with the remote transport: single-use, working for
5 minutes, replacing any outstanding code; 5 wrong codes cancel it. On the device, run the
lucy remote add line printed below, or enter the code in the phone page after checking that the
fingerprint it shows is the one printed here. Scopes are read, decide, steer, attach-view and
attach-input; read, decide and attach-view by default; never admin.
```

## lucy devices revoke

Shows the same help as [`lucy devices`](#lucy-devices).

## lucy remote

```text
Usage:
  lucy remote add <name> <https://ip:port> --fingerprint <sha256:...> --code <code>
  lucy remote ls
  lucy --remote <name> <command> ...

Pairs this machine with a lucy daemon's remote transport (LUCY-VIEW-006) and uses it. On the
daemon's machine, lucy devices pair --name <name> prints a one-time code, where the transport
listens, and its certificate's fingerprint. Here, lucy remote add sends the code only after the
daemon's certificate matches that fingerprint, and keeps the device's credential and the pinned
fingerprint in a 0600 file under your config directory (remotes/<name>.json); the credential is
never printed. Then lucy --remote <name> runs a command that only calls the daemon's API
against that daemon, for example lucy --remote home status, lucy --remote home questions or
lucy --remote home mcp, with the device's scopes: never admin. It refuses a command that acts on
this machine, such as config, runner, vault or check.
```

## lucy remote ls

See [`lucy remote`](#lucy-remote) for usage. The subcommand returns this when passed `--help`.

```text
error: lucy remote ls takes no arguments
help: run `lucy remote --help`
```

## lucy remote add

Shows the same help as [`lucy remote`](#lucy-remote).

## lucy replay

```text
Usage:
  lucy replay <org>/<run> [--recorder-dir <dir>] [--json]

Shows a run's session as its flight recorder kept it (LUCY-OPS-004): every line its program
wrote, its harness's protocol included, redacted as it was recorded, each with the time since
the first line and whether it came on standard output or standard error (a program run without a
harness writes both to one pipe, so all its lines are out). It reads the recording
on this machine only (recorder/<org>/<run>.jsonl in lucy's state directory, or --recorder-dir),
never through the daemon or --remote, and changes nothing. A recording is kept 14 days and holds
at most 16 MiB of a run; past that it says the recording was truncated.

  --json   prints the recording's lines as they are stored

What lucy recorded about the run itself is in lucy events --run <org>/<run>.
```
