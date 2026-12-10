---
id: changes
title: Changes
status: active
version: 167
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Changed

- lucy-review now allows the reviewer up to 8,192 tokens per reply, up from 4,096, so long
  findings lists are cut off less often and need fewer retries.
