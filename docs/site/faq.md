---
id: site-faq
title: FAQ
status: active
version: 4
owner: ar4mirez
requirements: []
---

# FAQ

## What is lucy?

A self-hosted supervisor for coding agents. Its daemon dispatches tasks, records what agents do,
applies policy and asks you to decide. See [Concepts](concepts.md) and
[Limitations](limitations.md).

## Which agents does it run?

Claude Code, at the version lucy pins and installs with `lucy preflight`. The review before a
push is a separate model call you configure
([review configuration](reference/configuration/adapter-binding.md#review-configuration)).

## What does it cost, and where can I see usage?

lucy is free and runs on your machine. Claude usage is billed to your subscription or API
account. `lucy flights` sums tokens and reported cost for each Flight.
[Usage and events](how-to/flight-log.md#usage-and-events)

## Can I use my Claude subscription?

Yes. See [Give the Pilot model access](get-started/model-access.md).

## Can it work on my GitHub repository?

Not as a first step. Try it on a [copy of your code](get-started/coding-flight.md#try-it-on-your-own-code).
Working on the real repository takes a [takeover](how-to/takeover.md).

## Does it need berth or Docker?

Not to start. Only [container Pilots](how-to/containers.md) do.

## Where does lucy keep its data?

An absolute XDG directory overrides the matching default.

| What | XDG override | Linux default | macOS default |
|---|---|---|---|
| Settings and resources | `$XDG_CONFIG_HOME/lucy/` | `~/.config/lucy/` | `~/Library/Application Support/lucy/` |
| Database, vault, worktrees and tools | `$XDG_DATA_HOME/lucy/` | `~/.local/share/lucy/` | `~/Library/Application Support/lucy/` |
| Logs, recordings and backups | `$XDG_STATE_HOME/lucy/` | `~/.local/state/lucy/` | `~/Library/Application Support/lucy/state/` |
| Sockets and runner registrations | `$XDG_RUNTIME_DIR/lucy/` | `lucy-<uid>/` in the temporary directory | `lucy-<uid>/` in the temporary directory |

## How do I uninstall it?

See [Upgrade and uninstall](how-to/upgrade.md#uninstall).

## How do I report a bug or a vulnerability?

[Open an issue](https://github.com/ar4mirez/lucy/issues/new) with `lucy --version`, your OS, the
command, what you expected and what happened, without credentials or private content. Report a
suspected vulnerability
[privately](https://github.com/ar4mirez/lucy/security/advisories/new).
