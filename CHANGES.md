---
id: changes
title: Changes
status: active
version: 162
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- The review rubric rates a security or policy boundary mismatch as a blocker when checking one
  representation and using or forwarding another lets a disallowed action through.
- Review findings with placeholder text or unusable file paths (absolute, escaping through `..`,
  or an unlisted one-character name) trigger the existing bounded retry, whose prompt names the
  rule that failed. Paths such as `./a.go` and `dir/` are accepted. If the retry is also invalid,
  lucy records a failed review.
