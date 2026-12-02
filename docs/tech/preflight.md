---
id: tech-preflight
title: "lucy: preflight"
status: active
version: 6
owner: ar4mirez
requirements: [LUCY-OPS-001, LUCY-OPS-002, LUCY-SEC-007]
---

# lucy: preflight

`lucy preflight` sets up and checks what lucy needs ([D8](../decisions/D8-built-in-vs-external.md)).
This page covers `lucy preflight`, which installs lucy's pinned tools (LUCY-OPS-001), and
`lucy preflight --check` (LUCY-OPS-002, LUCY-SEC-007) and `lucy preflight --repair` (LUCY-OPS-002).
The code is `internal/preflight`.

## What lucy preflight installs

lucy's manifest is embedded in the binary, each tool at an exact version; raising a pin is a pull
request. mise itself, git and a container runtime are OS prerequisites: `--check` checks them, and
`lucy preflight` never installs them.

| Tool | Pin | Installed |
|---|---|---|
| berth | none yet (`github:ar4mirez/berth`): lucy waits for the first berth release carrying berth#216 ([D16](../decisions/D16-pilots-in-berth-containers.md)), and 0.13.0, the latest, does not. Until then lucy installs and links no berth, and `--check` warns whatever berth is installed | always, once released |
| Claude Code | the adapter's pin, 2.1.332 (`claude`) | always |
| Node | 26.13.1 | with `--with node`, or with an axi tool |
| gh-axi, chrome-devtools-axi, lavish-axi | 0.1.52, 0.1.46, 0.1.98 (`npm:`) | with `--with <tool>` |

It installs them through mise in lucy's own space, `mise/` in lucy's data directory: mise runs
there with its data, cache, state and config directories, its global and system config files all
inside the space, and `MISE_CEILING_PATHS` set to the space, so it reads no config of yours and
looks for none above the space. It writes lucy's own `mise/config/config.toml` with the pins, and
links each tool's programs into `bin/` in lucy's data directory (both 0700). It never changes your
mise config, your shell files or your `PATH`, and it never runs sudo. A link in `bin/` is replaced
only when it is lucy's own link; anything else there is refused, never removed. lucy's own launches
use that link: `lucy runner --harness claude-code` with no command runs `bin/claude` when lucy's
link is there, else `claude` on `PATH`, and checks that same program's version.

It plans first: each tool, its pin, and `install`, `link` (lucy's space has that version but a
program of it in `bin/` is missing or is not lucy's link to that version's program) or `present`.
It installs and relinks only after a yes on a terminal, or with `--yes`; otherwise it changes
nothing, and with every tool present it says there is nothing to install. Tools are
installed one at a time, in manifest order, and each outcome is appended to `preflight.log` (0600)
in lucy's state directory; the first failure stops the run, with mise's reason.

## What --check reads

It only reads. It never runs sudo, never installs or changes anything, and never starts, stops or
inspects berth or any container: a container runtime is found by its binary on `PATH`, and berth's
pin is read from what mise lists in lucy's space, with a 10-second timeout (pinned there, with `bin/berth`
lucy's link to that version's program, the same rule the plan uses, passes; pinned but not so
linked, or a berth only on `PATH`, is a warning); neither is run.
Programs are looked for as lucy launches them: lucy's link in `bin/` first, then on `PATH`. Each check is **pass**, **warn**, **fail** or **unknown**, with what to do;
**unknown** means it could not be checked without root or a running daemon, and its fix names the
command to run by hand. `lucy preflight --check` exits 1 when any check fails; `--json` prints the
results as JSON.

| Area | Checks |
|---|---|
| inventory | git (2.38 or newer), mise (2024.12 or newer), a container runtime (docker, podman or Apple's container), berth, Claude Code at exactly the version lucy runs, and the optional tools (herdr, tmux, tailscale, node), as TECH.md section 7 lists them |
| invariants | lucy's data, state, runtime, vault and backups directories, its mise space and its bin directory (0700 or tighter) and its database and socket (0600 or tighter), each owned by you and not a symlink; the config directory, which holds settings only, is a warning (`chmod 700 <dir>`) when open to group or others; `remotes/` inside it is 0700 and each `remotes/*.json` 0600 and yours, or a fail, because they hold credentials; config.toml's `[remote] listen` (loopback or tailnet only); the audit chain, through the daemon |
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

## What --repair repairs

`lucy preflight --repair` repairs only what lucy owns, and nothing else:

- **Modes:** each of lucy's own directories and files that `--check` looks at (the data, state,
  runtime, vault, backups, remotes, tools, bin and config directories, the database, the socket,
  and each `remotes/*.json`) loses its group and other bits: a directory keeps its owner's bits up
  to 0700, a file up to 0600. Only a path that is yours, not a symlink and of the right kind; it
  checks again just before the chmod, and never changes `/` or your home directory. With
  `--socket <path>`, the socket's directory is one you named, not necessarily lucy's, so its mode
  is not repaired: it stays in the left list with a plain `chmod 0700 <dir>`, and a stale socket
  in it is left too until the directory is private.
- **A stale socket:** when the dial to the socket is refused (nothing listens) and the path is a
  socket directly in lucy's runtime directory, it is removed the way a starting daemon removes one:
  holding the runtime directory's lock, so a live daemon's socket is never removed (`ErrAlreadyRunning`).
  Only when that directory is private (yours, 0700), or --repair makes it so first; otherwise the
  socket is left, with a fix that says to make the directory private.
  A daemon that is slow or refuses for another reason is not stale, and its socket is left.
- **Pinned tools:** the install plan's `install` and `link` steps for the required tools and the
  optional ones lucy's space already has, as `lucy preflight` makes them.

Everything else is listed as left to you, with its fix: a path that is not yours or is a symlink,
the OS prerequisites, the audit chain, duplicate runs, expired leases, backups and the host
baseline. It shows its plan first and repairs only after a yes on a terminal, or with `--yes`;
each repair is appended to `preflight.log`, and the first failure stops it. It then checks again,
prints the summary, and exits 1 when any check still fails.
