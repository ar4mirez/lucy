---
id: changes
title: Changes
status: active
version: 154
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- Bench takeover thresholds count only correctness blockers. Baseline catches can be labeled
  `judgment` and are reported separately in `lucy bench report` and its new `--json` output.
  Re-importing catch kinds rescores any current replay.

- Live and bench code reviews get the full task goal and acceptance criteria first, followed by
  the diff, full changed files where they fit, and bounded references to unchanged files.
  `review.completed` records which paths the pack held in full, as diff hunks only, or as references.
- `lucy-review` rejects findings with a blank file, title or detail. An empty findings array is valid.
