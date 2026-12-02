---
id: tech-preflight
title: "lucy: preflight"
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-OPS-002, LUCY-SEC-007]
---

# lucy: preflight

`lucy preflight` sets up and checks what lucy needs ([D8](../decisions/D8-built-in-vs-external.md)).
This page covers `lucy preflight --check` (LUCY-OPS-002, LUCY-SEC-007); installing from the pinned
manifest and `--repair` are the next steps of slice 15. The code is `internal/preflight`.

## What --check reads

It only reads. It never runs sudo, never installs or changes anything, and never starts, stops or
inspects berth or any container: a container runtime and berth are found by their binaries on
`PATH` and not run. Each check is **pass**, **warn**, **fail** or **unknown**, with what to do;
**unknown** means it could not be checked without root or a running daemon, and its fix names the
command to run by hand. `lucy preflight --check` exits 1 when any check fails; `--json` prints the
results as JSON.

| Area | Checks |
|---|---|
| inventory | git (2.38 or newer), mise (2024.12 or newer), a container runtime (docker, podman or Apple's container), berth, Claude Code at exactly the version lucy runs, and the optional tools (herdr, tmux, tailscale, node), as TECH.md section 7 lists them |
| invariants | lucy's data, state, config, runtime, vault and backups directories (0700 or tighter) and its database and socket (0600 or tighter), each owned by you and not a symlink; config.toml's `[remote] listen` (loopback or tailnet only); the audit chain, through the daemon |
| incidents | the daemon answering on its socket (a socket with no daemon is a stale socket, a fail); no flight with two live runs; no lease a minute past its expiry; a backup under 26 hours old |
| host | disk encryption (a LUKS device under `/` and `/home`; FileVault on macOS), a firewall (ufw, firewalld or nftables active; the application firewall on macOS), snapshots of `/home` (btrfs or ZFS with snapper or timeshift; a Time Machine destination on macOS), and automatic OS updates (unattended-upgrades or dnf-automatic; macOS's scheduled checks) |

The host baseline (LUCY-SEC-007, checklist 4.7) is advice: a baseline not met is a warning, never a
fail, because lucy still runs; it is the machine that is weaker. Probes run with no shell, a
scrubbed environment (`PATH`, `HOME`, `LANG=C`) and a 10-second timeout, and only their standard
output is read.
