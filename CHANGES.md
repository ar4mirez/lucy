---
id: changes
title: Changes
status: active
version: 152
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- `lucy-review` rejects findings with a blank file, title or detail. An empty findings array is valid.
