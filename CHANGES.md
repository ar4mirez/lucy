---
id: changes
title: Changes
status: active
version: 164
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- A review now shows the surrounding code of a changed source file that is too large for the
  context cap: the functions holding the changes, the same-file code they use and, for non-Go
  files, the lines around each change. Before, such a file was seen only as its diff
  ([review context](docs/tech/check.md#review)).
