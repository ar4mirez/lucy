---
id: changes
title: Changes
status: active
version: 88
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- `lucy preflight --repair` repairs only what lucy owns: it takes group and other bits off lucy's own
  directories and files (only those that are yours and not symlinks), removes a stale socket while
  holding the daemon's lock (only when nothing listens on it), and installs or relinks the pinned
  tools in lucy's space. It shows its plan and what it leaves to you first, repairs only after a yes
  on a terminal or with `--yes`, records each repair in preflight.log, then checks again.
- `lucy preflight` installs the tools lucy runs from its embedded, pinned manifest: berth 0.13.0 and
  Claude Code at the version lucy runs, and with `--with` Node and the axi tools (gh-axi,
  chrome-devtools-axi, lavish-axi). It installs through mise in lucy's own space, links the programs
  into lucy's bin directory, and never changes your mise config, shell files or PATH. It shows its
  plan first and installs only after a yes on a terminal, or with `--yes`, recording each install in
  preflight.log. A tool whose program link in lucy's bin directory is missing or wrong is planned as
  `link` and relinked, after the same yes. `lucy runner --harness claude-code` runs lucy's own
  claude link when there is one. `lucy preflight --check` now finds berth's pin in lucy's space
  (pinned but not linked, or a berth only on PATH, is a warning) and looks for programs in lucy's
  bin directory first.
- `lucy preflight --check` checks what lucy needs and how the machine is set up, reading only and
  never with sudo: the inventory (git, mise, a container runtime, berth, Claude Code at the version
  lucy runs, the optional tools), lucy's own directories and files, the remote transport's
  addresses, the audit chain, the incident classes (a stale socket, the daemon's lock held by a
  process that does not answer, a flight with two live runs, a lease past its expiry, an old
  backup), and the host baseline (disk encryption, a firewall, snapshots of /home, automatic OS
  updates) on Linux and macOS. Each check says pass, warn, fail or unknown and what to do; it exits
  1 on any fail, and `--json` prints the results as JSON.
- lucy backs its database up once a day on its own: a consistent copy taken while it runs, into
  `backups/` in its state directory (0600 files in a 0700 directory), verified on the copy
  (SQLite's integrity check and the audit chain) and recorded; it keeps the newest 7. `lucy backup`
  takes one now, `lucy backup ls` lists them, and `lucy backup --to <dir>` copies the newest to a
  directory you name, only your own and outside lucy's directories, verified there before it takes
  the backup's name (a copy already there is refused, never replaced). Backups never
  hold the vault; `docs/runbooks/backup.md` covers backing it up and restoring (OpenRPC revision
  44: `backup.take`, `backup.list`, `backup.copy`).
