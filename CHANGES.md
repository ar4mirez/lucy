---
id: changes
title: Changes
status: active
version: 206
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- `lucy tui` no longer leaves tab characters on the screen, which broke pane borders and the `?` page's
  columns: the renderer is kept from moving the cursor with tabs, and a tab in free text reads as
  space ([#268](https://github.com/ar4mirez/lucy/issues/268)).
