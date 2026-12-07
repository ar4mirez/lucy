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

- Review findings with placeholder text or unusable file paths (absolute, escaping through `..`,
  or an unlisted one-character name) trigger the existing bounded retry, whose prompt names the
  rule that failed. Paths such as `./a.go` and `dir/` are accepted. If the retry is also invalid,
  lucy records a failed review.
