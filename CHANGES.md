---
id: changes
title: Changes
status: active
version: 223
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- The worktree pool repairs fetch refspecs on existing base clones so Flights can start from
  the remote branch.

