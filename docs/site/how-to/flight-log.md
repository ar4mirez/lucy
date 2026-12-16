---
id: site-how-to-flight-log
title: Flight log, backups and proofs
status: active
version: 3
owner: ar4mirez
requirements: []
---

# Flight log, backups and proofs

lucy records everything in one database: every run, decision and privileged action.

## Usage and events

```sh
lucy flights
lucy events --run 'acme/greeting#1'
```

- `lucy flights` adds up `tokens` and `cost` across a Flight's runs. Cost is in US dollars, as
  reported by Claude Code. Your provider's billing is the record of actual charges.
- `lucy events --run` lists a run's events, oldest first. `usage` rows hold token details. Use
  `--after` with the last sequence number for the next page.

## Proofs and the audit log

```sh
lucy proof show 'acme/greeting#1'
lucy audit verify
(umask 077; mkdir -p "$HOME/lucy-audit")
lucy audit export --org acme --to "$HOME/lucy-audit"
```

- A run that pushed has a signed **proof**: the commit, its checks, the review and the push
  decision. `verified: true` means the signature holds. A run that pushed nothing has none.
- The audit log is hash-chained. `lucy audit export` writes it with a signature that can be
  checked without your database. The export command prints how.

## Backups

The daemon backs its database up each day, and on demand:

```sh
lucy backup
lucy backup ls
```

The [backup runbook](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/runbooks/backup.md)
covers restoring. A backup does not include your config or vault: copy those separately.

## Worktrees

A coding run works in its own checkout. lucy frees it after a push, and **quarantines** it, with
the work kept, when nothing was delivered.

```sh
lucy worktree ls
```

Remove a quarantined one with `lucy worktree discard <slot> --confirm <slot>`, using the slot's
name from that list twice.
