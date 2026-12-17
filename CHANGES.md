---
id: changes
title: Changes
status: active
version: 188
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Fixed

- `lucy check` no longer reuses a failed stage. Only a pass is reused for the same tree and stage
  config; a stage that failed runs again, so a flaky test can pass on the same tree instead of
  failing from the cache until the tree changes (#234). The failure is still recorded.
- A failing stage shows the lines that say what failed before the end of its output: go test's
  `--- FAIL` lines with their messages and `FAIL pkg` lines, panics and other `FAIL` lines, found
  as the output goes by, so a failure above the last 40 lines is not hidden. The Pilot's fix
  prompt and the run's event text carry the same lines first (#234).
- The output of `lucy check` and its event text show a tab as spaces, not as the text `\u0009`.
