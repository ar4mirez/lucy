---
id: changes
title: Changes
status: active
version: 215
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Fixed

- **A stale approval holds the merge for you; it no longer denies it**
  ([#287](https://github.com/ar4mirez/lucy/issues/287)). When a Flight's pull request head or base
  changes after you approved it (a `lucy refresh` run, for one), the merge held no decision and
  stayed `denied: merge.posture` for ever, and `lucy approve` was refused. It now holds, with an
  open decision in `lucy decisions` and the TUI whose reason names the older head or base, and one
  `lucy approve` clears it. A Flight an earlier version left in review on that denial is decided
  again on its own after the upgrade. A stale approval never merges anything by itself; real
  refusals stay denials; `merge.proof`, the blocked paths and the push gate are unchanged.
