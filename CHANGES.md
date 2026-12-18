---
id: changes
title: Changes
status: active
version: 198
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- `lucy tui` can cancel a flight. `c` on a flight in the flights view, or on a run in the runs view, asks `y/n` and then cancels the flight with `flights.cancel`, the call `lucy cancel` and the MCP `cancel` tool make; from the runs view it names the run, so a run that is no longer the flight's current one cancels nothing. The footer lists the key. A flight the dashboard shows as finished (`grounded`, `takeoff`, `outside`, `reported`, `pushed`), in review or holding, or not flown by the Tower is refused with a message saying why, and nothing is sent; a refusal from the daemon, for a flight that changed since the last refresh, is shown the same way.
- `lucy tui` can act on a decision. In the decisions view, `a` approves a held merge, as `lucy approve` does, or lists the options a Pilot's question offered and answers with the picked one, as `lucy answer` does; nothing is sent until `y`. A question with no offered options, or with several questions at once, and other kinds of decision stay with the CLI.
