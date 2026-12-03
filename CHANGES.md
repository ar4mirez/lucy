---
id: changes
title: Changes
status: active
version: 124
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Fixed

- Claude Code runs record the output tokens Claude Code reports (#147). Each message is counted once
  at the latest usage its lines carry, and each turn is topped up to its result line's totals; runs
  recorded before this stay as they were.
