---
id: site-using-cli
title: Everyday commands
status: active
version: 6
owner: ar4mirez
requirements: []
---

# Everyday commands

lucy has two long-running processes you start, the **daemon** and a **runner** per org, plus a
**gateway** for orgs that need credentials. Everything else is a short command that asks the
daemon. `lucy <command> --help` explains any of them, and the
[command reference](../reference/cli/index.md) lists them all.

## Run lucy

| Task | Command |
|---|---|
| Start the daemon and dispatch ready Flights | `lucy daemon --dispatch` |
| Start a runner for one org | `lucy runner --org acme --harness claude-code` |
| Start the org's gateway | `lucy gateway --org acme --passphrase-file <file>` |
| Is the daemon up? | `lucy status` |
| Let live runs finish, then stop the runner | `lucy runner drain --org acme` |
| Stop the daemon | `lucy daemon stop` |

## Change what lucy does

lucy reads `*.yaml` files from its `resources/` directory
([Declare your org](../how-to/declare-org.md)).

| Task | Command |
|---|---|
| Check files without the daemon | `lucy config validate` |
| Make the running daemon re-read them | `lucy config reload` |
| See what it admitted, and why not | `lucy config status` |
| Write a new Flight without YAML | `lucy flight new --org acme --runway web --from-issue 42 --dry-run`, then again without `--dry-run` ([Flight](../reference/configuration/flight.md#write-one-without-yaml)) |

A new Flight starts on reload. A reload can tighten rules, never loosen them: restart the daemon
for that. A new gateway route needs the daemon **and** the gateway restarted.

## Watch

| Task | Command |
|---|---|
| Flights, their state and token use | `lucy flights` |
| The dashboard | `lucy tui` ([guide](tui.md)) |
| Follow one run | `lucy attach 'acme/greeting#1'` |
| Every event of a run | `lucy events --run 'acme/greeting#1'` |
| A research report | `lucy flights report acme/hello` |

A run is `<org>/<flight>#<number>`. Quote it, because `#` starts a comment in a shell.
Commands that print tables take `--json`.

## Decide

lucy waits for you. Nothing is approved by silence.

| Task | Command |
|---|---|
| Everything waiting on you | `lucy decisions` |
| Open questions | `lucy questions` |
| Answer one | `lucy answer greeting "yes, use the second option"` |
| Approve a merge lucy holds | `lucy approve <flight>` |
| Bring a pull request up to date, or prove its head | `lucy refresh <flight>` |
| Request a fresh review of the whole pull request | `lucy refresh --full-review <flight>` |
| Stop a Flight and its run | `lucy cancel <org>/<flight>` |
| Change a Flight's goal and acceptance while it flies | edit its file, `lucy config reload`, then `lucy respec <org>/<flight>` |

[Decisions and questions](../how-to/decisions.md) explains what gets held. `lucy respec` takes from the
reloaded file only the goal and acceptance, from the next run, recorded under your name, and refuses
any other difference; see [re-specifying a flight](https://github.com/ar4mirez/lucy/blob/main/docs/tech/respec.md).

## Check the record

| Task | Command |
|---|---|
| Verify the audit log | `lucy audit verify` |
| Export it, signed | `lucy audit export --org acme --to <directory>` |
| Show the proof of a push | `lucy proof show 'acme/greeting#1'` |
| Run a repository's checks yourself | `lucy check acme/hello` (inside a clone; daemon running) |
| Back up the database | `lucy backup`, then `lucy backup ls` |

[Flight log, backups and proofs](../how-to/flight-log.md) has the details.

## From Claude chat

`lucy mcp` serves a small set of these as MCP tools. Add it to your MCP client as a stdio server
with the command `lucy` and the argument `mcp`. It can read status, Flights, events, questions,
decisions and reports, answer a question, approve, cancel, and write a new Flight (`flight_new`).
It cannot merge or push, and it changes no other config. [Use lucy from Claude chat](../how-to/mcp.md)
lists the tools.
