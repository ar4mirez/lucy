---
id: changes
title: Changes
status: active
version: 85
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- lucy backs its database up once a day on its own: a consistent copy taken while it runs, into
  `backups/` in its state directory (0600 files in a 0700 directory), verified on the copy
  (SQLite's integrity check and the audit chain) and recorded; it keeps the newest 7. `lucy backup`
  takes one now, `lucy backup ls` lists them, and `lucy backup --to <dir>` copies the newest to a
  directory you name, only your own and outside lucy's directories, verified there before it takes
  the backup's name (a copy already there is refused, never replaced). Backups never
  hold the vault; `docs/runbooks/backup.md` covers backing it up and restoring (OpenRPC revision
  44: `backup.take`, `backup.list`, `backup.copy`).
