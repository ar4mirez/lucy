---
id: site-faq
title: FAQ
status: active
version: 3
owner: ar4mirez
requirements: []
---

# FAQ

## What is lucy?

lucy is a self-hosted supervisor for coding agents. Its daemon dispatches work, records what
agents do, applies policy and asks for decisions. Bring your own agent login or model account.
The {{ lucy_release }} release is for trying research and local fixture work. See [Concepts](concepts.md)
and [Limitations](limitations.md).

## Which agents does it run?

lucy runs Claude Code 2.1.332 as its integrated Pilot harness in {{ lucy_release }}. The harness handles
research and coding Pilots. Supervision and code review use separate model configuration.
See [Install and preflight](get-started/install.md#check-the-machine) and the
[review adapter](reference/configuration/adapter-binding.md).

## What does it cost, and where can I see usage?

lucy itself is free to use and runs on your machine. Your Claude Code account and any model APIs you
configure have their own billing. `lucy flights` sums the tokens and reported US dollar cost
for each Flight. Review individual `usage` events with `lucy events --run`. These are reported
figures. Use your provider's billing records for actual charges. See
[Read the flight log and usage](how-to/flight-log.md).

## Where does lucy keep its data?

Set an absolute XDG directory to override the corresponding default. The table lists paths
for a default installation.

| What | XDG override | Linux default | macOS default |
|---|---|---|---|
| Settings and resources | `$XDG_CONFIG_HOME/lucy/` | `~/.config/lucy/` | `~/Library/Application Support/lucy/` |
| SQLite database, vault, worktrees and tools | `$XDG_DATA_HOME/lucy/` | `~/.local/share/lucy/` | `~/Library/Application Support/lucy/` |
| Logs, recorders and backups | `$XDG_STATE_HOME/lucy/` | `~/.local/state/lucy/` | `~/Library/Application Support/lucy/state/` |
| Daemon and gateway sockets, runner registrations | `$XDG_RUNTIME_DIR/lucy/` | `lucy-<uid>/` in the system temporary directory | `lucy-<uid>/` in the system temporary directory |

Per-run sockets live under the runner's root or the mounted run directory. If you chose paths
with command-line flags, check those too. See the
[configuration reference](reference/configuration/index.md) and the
[backup guide](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/runbooks/backup.md).

## How do I uninstall it?

Drain runners with `lucy runner drain`, stop gateways, then run `lucy daemon stop`. For a
global mise installation, remove the tool request with `mise unuse -g github:ar4mirez/lucy`.
For a project installation, run `mise unuse github:ar4mirez/lucy` from the project instead.
If you installed without adding a tool request, use `mise uninstall github:ar4mirez/lucy`. A
remaining tool request can keep the binary installed.
Once you have backed up what you want to keep, you can remove lucy's config, data and state
directories [listed above](#where-does-lucy-keep-its-data). Those directories are separate from
the installed binary. If you only used the throwaway walkthrough, follow
[its cleanup steps](get-started/finish.md#clean-up).

## How do I report a bug or a vulnerability?

For a bug, [open a GitHub issue](https://github.com/ar4mirez/lucy/issues/new). Include
`lucy --version`, your OS, what you ran, what you expected and what happened. Remove credentials
and private content from logs. For a suspected vulnerability,
[report it privately through GitHub](https://github.com/ar4mirez/lucy/security/advisories/new).
See the [security policy](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/SECURITY.md#reporting-a-vulnerability).
