---
id: changes
title: Changes
status: active
version: 225
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- Refresh reviews focus on changes introduced by the refresh when Lucy reviewed and pushed the
  starting head under the same goal and acceptance. Identical inputs reuse the recorded verdict,
  including blockers. Owners can request a fresh full review with `lucy refresh --full-review`.

- Active runs stop with the recorded reason `access window of 4h reached` when their gateway
  access window ends, also when the work fails on a refused call first. An unacknowledged
  answer is withheld once its window ends. Runs waiting on an owner question can still resume
  with fresh access when the owner answers.
- The worktree pool repairs fetch refspecs on existing base clones so Flights can start from
  the remote branch.

