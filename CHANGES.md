---
id: changes
title: Changes
status: active
version: 67
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- lucy lints what it publishes before any push: every commit message of the run and the pull
  request's title and body. A local path, a bare `@handle` outside code, anything that looks like a
  secret, an internal note, another org's name, or one of the org's own deny terms (`spec.public.deny`
  in its Airspace, with an owner-quote marker beside one named as such) holds the push with the new
  push gate `public-text`, naming where and the rule but never the text. Findings in the run's own
  commit messages go back to the Pilot within the same fix rounds. lucy now writes the pull
  request's body itself, from the flight's goal and acceptance test (policy rule set version 12).
