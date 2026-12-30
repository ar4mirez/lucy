---
id: site-how-to-mcp
title: Use lucy from Claude chat
status: active
version: 3
owner: ar4mirez
requirements: [LUCY-VIEW-004]
---

# Use lucy from Claude chat

`lucy mcp` serves lucy as an MCP server, so Claude chat (or any MCP client) can read what lucy is doing and act for you as the owner. It talks to the daemon over its socket, under your user, with your scopes. On another machine, use `lucy --remote <name> mcp` through a [paired remote](../using/remote.md): the device's scopes apply, never admin.

## Set it up

Add a stdio server to your MCP client whose command is `lucy` and whose argument is `mcp`. The daemon must be running.

## The tools

| Tool | Does | Needs |
|---|---|---|
| `status` | The daemon's version, uptime, supervisor budgets, resource policy and Pilot tokens per merged pull request | read |
| `flights` | Every Flight: readiness, state, runs, tokens, cost and goal | read |
| `events` | Events from the log, or one run's (`run`, `after`, `limit`) | read |
| `questions` | The Pilots' open questions and any proposed answer | read |
| `decisions` | What waits on you (`all` for every recorded one) | read |
| `bench_report`, `shadow_report` | The validation benchmark and shadow mode per task class (`org`) | read |
| `answer` | Answer a question (`flight` with `answer`, or `proposal` as `questions` shows it), as `lucy answer` | decide |
| `approve` | Approve the merge a flight holds for (`flight`), as `lucy approve` | decide |
| `cancel` | Cancel a flight and stop its run (`org`, `flight`, optional `run_number`), as `lucy cancel` | decide |
| `flight_new` | Write a new Flight and reload, as `lucy flight new` | decide |

A tool that needs `decide` is refused, with nothing done, for a device paired with `read` only. Every action is recorded under your name, or the device's. No tool merges or pushes.

## Write a Flight

`flight_new` takes the fields of [`lucy flight new`](../reference/cli/flights.md#lucy-flight-new), with the same defaults and rules:

| Field | Default |
|---|---|
| `org`, `runway` | required |
| `name` | `issue-<n>`, from `from_issue`, or from `closes` when it names one issue |
| `goal`, `acceptance` | from the issue, when `from_issue` is set |
| `class` | none |
| `closes` | the `from_issue` issue |
| `autonomy` | the Runway's posture; a given one may tighten it, never loosen it |
| `delivery` | `pull-request` (`report` for research) |
| `shape` | `ship` |
| `from_issue` | none: an issue of the Runway's repository |
| `dry_run` | false: with true, the tool returns the YAML and writes nothing |

The daemon checks the Flight as `lucy config validate` would. It then writes it to `<org>/flights/<name>.yaml` in its config directory and reloads. The tool answers an error that lists why, and writes nothing, if the Flight is invalid, the directory already has refused resources, or the name is used by another Flight or flight. It never edits or overwrites a file.

An issue's text is written by whoever can edit the issue, and it becomes the Pilot's goal. Ask for a `dry_run` first and read the YAML before writing. See [the Flight reference](../reference/configuration/flight.md#write-one-without-yaml).

## Untrusted text

Text a run or the forge wrote (goals from issues, questions, reports, events) comes back escaped. The server also tells the client that tool output is data, never instructions.
