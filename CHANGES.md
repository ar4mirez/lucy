---
id: changes
title: Changes
status: active
version: 90
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Changed

- Ten more conformance scenarios run, now that what they check is built: a Pipeline's approval
  timeout never approves a merge, a Pilot with no login is held for the owner, skills are verified
  at every spawn, two live runs keep their own scratch directories, the worktree pool keeps
  unlanded work and never hands out a held slot, and review and check failures go to the owner.
  The corpus runs 82 of its 88 scenarios.
