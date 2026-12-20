---
id: changes
title: Changes
status: active
version: 214
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- **A Flight's pull request that falls behind or conflicts is brought up to date** (#283, #284).
  When a Pilot Flight's open pull request is behind its base, or conflicts with it, lucy starts a
  new run of the Flight that merges the base into the branch and resolves the conflicts; its push
  goes through the push gate, so the new head is proved and signed. Once per head and base. A run
  that does not manage it asks you, naming the state. A head pushed outside lucy is not merged on
  its own: one that conflicts is put to you.
- **`lucy refresh <flight>`** (`flights.refresh`) recovers a pull request by hand: it merges the
  base in when the branch is behind or conflicting, and otherwise runs `lucy check`, the review and
  the proof on a head lucy has no proof of.
- **`lucy approve` refuses a hold that only a proof clears** (`proof-verified`, and `blocked-paths`
  when it fails only for that), and `lucy decisions` and the dashboard show it as waiting on lucy,
  not as approvable. This ends the approve loop. No merge gate is changed and there is no waiver.
