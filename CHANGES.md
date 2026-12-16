---
id: changes
title: Changes
status: active
version: 183
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- `lucy tui`: Enter on a finished run now shows what it stored (events, output and logs) in a
  scrollable view, instead of flickering back to the list. In a live run's hand-off, q and Esc
  return to the list as Ctrl-C does (`lucy attach --quit-keys`).
