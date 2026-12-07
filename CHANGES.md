---
id: changes
title: Changes
status: active
version: 161
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- Review findings with placeholder text or implausible file paths trigger the existing bounded
  retry. If the retry is also invalid, lucy records a failed review.
