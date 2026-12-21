---
id: changes
title: Changes
status: active
version: 216
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- **Re-specify a Flight in flight with `lucy respec`**
  ([#290](https://github.com/ar4mirez/lucy/issues/290)). Editing a Flight file and running
  `lucy config reload` never changed the goal or the acceptance of a Flight already flying, so its
  refresh run's review kept blocking on the wording it was dispatched with. Edit the file, reload,
  then `lucy respec <org>/<flight>` (`flights.respec`, decide scope): the Tower records
  `task.respecified` with your name and the new goal and acceptance, and applies it from the next
  run. The next run, its review's acceptance and a pull request's text use it; a Pilot already
  working keeps its goal; a restart replays it. Only the goal and acceptance change: lucy refuses,
  naming the difference, when the file's runway, class, closes, delivery, autonomy or shape is not
  the Flight's, and for a Flight that ended or a holder flight, so no autonomy or merge gate is ever
  loosened. A reload never does it by itself. `lucy flights` shows the acceptance in force, and
  who re-specified it. See [re-specifying a flight](docs/tech/respec.md).
