---
id: changes
title: Changes
status: active
version: 105
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Changed

- lucy preflight pins no berth until a berth release carries berth#216 (supervised processes,
  socket mounts, tool pins and placement keys), which m1 slice 18 builds on: berth 0.13.0 does
  not. The plan lists berth as `awaiting`, installs and links none, and `--check` warns whatever
  berth is installed. lucy's berth contract excerpt now holds those operations, copied from
  berth's main branch at a named commit until that release.
