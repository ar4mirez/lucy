---
id: changes
title: Changes
status: active
version: 77
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- `lucy attach <org>/<run>` shows a run's live session in any terminal: what its Pilot streams and
  what lucy records about the run, escaped, as it happens. Ctrl-C detaches and the session keeps
  running. It is view-only by default; with `--input`, a line typed while the run asks a question
  answers it as `lucy answer` would (`attach.read`, scope `attach-view`; OpenRPC revision 41).
