---
id: changes
title: Changes
status: active
version: 181
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- Policy rule set 19: a ship Pilot may run shell commands, so it can build, test, commit and push
  in its checkout, but only when the daemon has proven its run placed in its own org's container
  (`exec.own-container`). Host, unproven, research and validation runs and every other actor are
  still refused, as are the fetch tools. A shell there can also reach the run's gateway socket and
  the container's network ([Pilot isolation](SECURITY.md#pilot-isolation)).
- A shell command of several lines is no longer refused as holding a control character: newlines
  and tabs are accepted in a command; other control and invisible characters are not.
