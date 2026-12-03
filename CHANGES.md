---
id: changes
title: Changes
status: active
version: 129
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- GitHub App authentication for forge requests and cleared pushes. The gateway uses the org's
  vault entries to mint and cache repository-scoped installation tokens.
- A cleared GitHub push has a single-use gateway capability for one repository, branch and pair
  of commit IDs. The host runner keeps the capability out of the Pilot's container.
- A GitHub forge client for the Tower, with decision-bound writes through each org's gateway,
  check mapping, conditional reads and rate-limit recovery.
- Daemon forge configuration for a per-org gateway route and verified GitHub App bot identity.
  Each Runway can choose squash or merge. An org whose gateway starts late is verified on its next
  use. The owner can test the integration on a throwaway repository using the
  [live forge runbook](docs/runbooks/github-forge-live.md).

### Changed

- Every Tower forge write carries the sequence of its cleared policy decision. The Tower uses
  the org's forge account to recover merges whose reply was lost, and holds workflow changes
  for explicit owner approval in every merge posture.

### Fixed

- A GitHub rate limit backs off the Tower's merge step without counting toward the failed-merge
  limit.
- Claude Code runs record the output tokens Claude Code reports (#147). Each message is counted once
  at the latest usage its lines carry, and each turn is topped up to its result line's totals; runs
  recorded before this stay as they were.
