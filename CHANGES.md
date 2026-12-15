---
id: changes
title: Changes
status: active
version: 176
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- **preflight:** the container check no longer fails on berth's own `BERTH_CREDENTIALS` variable
  (berth 0.16.0's credential mode, the word `mediated` or `stored`). Only that exact name is exempt,
  and only from the credential-like-name finding; any other credential-like name, a secret value
  kind or a gateway-binding name still fails.
