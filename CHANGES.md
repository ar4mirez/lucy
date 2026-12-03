---
id: changes
title: Changes
status: active
version: 126
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- A GitHub forge client for the Tower, with decision-bound writes through each org's gateway,
  check mapping, conditional reads and rate-limit recovery.

### Changed

- Every Tower forge write carries the sequence of its cleared policy decision. The Tower uses
  the org's forge account to recover merges whose reply was lost, and holds workflow changes
  for explicit owner approval in every merge posture.

### Fixed

- Claude Code runs record the output tokens Claude Code reports (#147). Each message is counted once
  at the latest usage its lines carry, and each turn is topped up to its result line's totals; runs
  recorded before this stay as they were.
