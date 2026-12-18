---
id: changes
title: Changes
status: active
version: 211
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- `lucy flight new` writes a Flight resource from flags, so a Flight needs no hand-written YAML: `--org`, `--runway`, `--name` (by default `issue-<n>`), `--goal`, `--acceptance`, `--class`, `--closes`, `--autonomy` (by default the Runway's posture, never looser), `--delivery` (by default `pull-request`), `--shape` (by default `ship`), `--from-issue` to fill the goal, acceptance and closes from a forge issue, and `--dry-run` to print the YAML. The daemon checks the config directory with the new file in it as `lucy config validate` does, writes `<org>/flights/<name>.yaml` only when the Flight is valid, Ready and its name is free, records `config.flight_created` under your name and reloads; otherwise it writes nothing and lists why. The MCP tool `flight_new` does the same, with `decide` scope as `answer`, `approve` and `cancel`. API method `flights.new` (OpenRPC revision 62): restart the daemon after updating ([writing a Flight](docs/tech/flight-new.md)).
