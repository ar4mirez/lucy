---
id: changes
title: Changes
status: active
version: 186
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- The documentation is reorganised around one path: the README, then Start here (install, model
  access with a subscription or an API key, a first research Flight and a coding Flight with a
  real model review), then using lucy, configuration reference, troubleshooting and a developer
  guide. The user docs no longer carry the demo walkthrough, milestone status or design notes.
- The docs now install a named release: mise holds back very new releases, so `@latest` could
  install an older lucy than the docs describe. They also cover berth setup for container Pilots,
  `config.toml`'s `[remote]` setting and the `lucy-check` and `lucy-review` settings. The command
  reference is regenerated from 0.24.4.
