---
id: changes
title: Changes
status: active
version: 159
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- Require a same-issue adjudication for benchmark credit. Imports can correct blocking labels
  and specify verified anchors while keeping the original locations. Reports list same-issue
  findings rated below blocker.

- Ask lucy-review to trace a concrete failure before rating severity and give the violated contract
  and observable consequence in each blocker or major finding.
- Include short passages from paths named in review goals and acceptance criteria before full
  changed files and incidental references. The review record lists their paths under `linked`.
- Define `blocker`, `major` and `minor` in the lucy-review rubric and share those definitions with
  the findings schema so the reviewer can identify defects that must be fixed before delivery.
