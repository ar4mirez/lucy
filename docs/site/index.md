---
id: site-home
title: Home
status: active
version: 7
owner: ar4mirez
requirements: []
---

# lucy

lucy is a supervisor for coding agents that runs on your own machine. You describe a task, a
Claude Code agent works on it, and lucy decides what that agent is allowed to do. It records
everything, and asks you when a decision is yours.

**[Start here](get-started/start-here.md)** to install lucy and run your first task.

## How it works

| You | lucy |
|---|---|
| Describe a task in a YAML file: a **Flight** | Checks that it is ready and dispatches it |
| Watch from the terminal or the dashboard | Runs a Claude Code agent, a **Pilot**, to do it |
| Answer questions and approve merges | Holds those until you do. Silence approves nothing |
| Read the report or the branch | Keeps an audit log, and signs a proof of every push |

Rules in code, not the model, decide every privileged action: **models propose, deterministic
policy decides.** lucy serves one person. Each organisation you work for is an **Airspace** with
its own credentials and rules. [Concepts](concepts.md) explains the words.

## What works in {{ lucy_release }}

- **Research Flights.** A Pilot investigates, asks you questions and delivers a report.
- **Coding Flights on a practice repository** on your disk: the Pilot changes files, lucy runs
  your checks and a model review, and pushes the run's own branch.
- **A terminal dashboard**, a CLI, access from a paired device, and an MCP server for Claude chat.
- **Container Pilots** on Linux, in a [berth](https://github.com/ar4mirez/berth) container.

Coding Flights on a **real repository** are opt-in and need evidence from earlier work first.
Read [Limitations](limitations.md) before you plan around lucy. It is early software.

## Where to go

| I want to | Read |
|---|---|
| Install lucy and run a first task | [Start here](get-started/start-here.md) |
| Use it day to day | [CLI](using/cli.md) and [dashboard](using/tui.md) |
| Look up a setting | [Configuration reference](reference/configuration/index.md) |
| Fix a problem | [Troubleshooting](troubleshooting.md) |
| Work on lucy itself | [Developer guide](developer.md) |
