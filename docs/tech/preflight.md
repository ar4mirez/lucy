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
| invariants | lucy's data, state, runtime, vault and backups directories (0700 or tighter) and its database and socket (0600 or tighter), each owned by you and not a symlink; the config directory, which holds settings only, is a warning (`chmod 700 <dir>`) when open to group or others; `remotes/` inside it is 0700 and each `remotes/*.json` 0600 and yours, or a fail, because they hold credentials; config.toml's `[remote] listen` (loopback or tailnet only); the audit chain, through the daemon |
| incidents | the daemon answering on its socket; the daemon's lock; no flight with two live runs; no lease a minute past its expiry; a backup under 26 hours old |
| host | disk encryption (a LUKS device under `/` and `/home`; FileVault on macOS), a firewall (ufw, firewalld or nftables active; the application firewall on macOS), snapshots of `/home` (btrfs or ZFS with snapper or timeshift; a Time Machine destination on macOS), and automatic OS updates (unattended-upgrades or dnf-automatic, a warning when apt's are off; macOS's scheduled checks) |

**The socket and the lock.** A socket on which the dial is refused (nothing listens) is a stale
socket, a fail. Any other `status.get` error, such as a timeout from a busy daemon or a refused
call, is unknown, with the error. `--check` never takes the daemon's lock (`lucy.lock` in the
runtime directory), not even briefly. The runtime directory and the lock are the ones beside the
socket checked, so `--socket <path>` checks that daemon's, as `lucy daemon --socket` keeps them. On
Linux it reads `/proc/locks` for a flock on the lock file's inode and checks that the holder's
`/proc/<pid>` exists: held while the daemon answers is a pass; held while nothing listens on the
socket (the dial is refused) is a fail (stop that process, then start `lucy daemon`); held while
`status.get` timed out or was refused for another reason is unknown, with the error; not held and
no daemon is unknown (not running); `/proc/locks` unreadable is unknown with the command to run. On
btrfs the lock file's device may not match the one `/proc/locks` prints, so the lock is not found
and the check reports unknown, never a wrong fail. On macOS it is a pass when the daemon answers
and otherwise unknown, with `lsof <lockfile>` to run by hand. With more runs than `--check` pages
through, the run checks are unknown, not pass.

The host baseline (LUCY-SEC-007, checklist 4.7) is advice: a baseline not met is a warning, never a
fail, because lucy still runs; it is the machine that is weaker. Probes run with no shell, a
scrubbed environment (`PATH`, `HOME`, `LANG=C`, `LC_ALL=C`) and a 10-second timeout; their standard
output is read, with standard error added only when a probe fails (mise shims warn on stderr).
