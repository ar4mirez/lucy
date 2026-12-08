---
id: changes
title: Changes
status: active
version: 165
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- The review rubric rates it a blocker when output, data, or events that a published contract or
  documented field promises are dropped or cut short on a reachable normal path, even when a later
  fix is possible.
- A review now shows the surrounding code of a changed source file that is too large for the
  context cap: the functions holding the changes, the same-file code they use and, for non-Go
  files, the lines around each change. Before, such a file was seen only as its diff
  ([review context](docs/tech/check.md#review)).
