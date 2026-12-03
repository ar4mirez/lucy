---
id: changes
title: Changes
status: active
version: 133
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

### Added

- A user documentation site in `docs/site/`, built with MkDocs Material (`mise run docs-build`):
  Home, Get started, Concepts and seven How-to guides for lucy 0.17.0.
- A Security page for users covering lucy's vault, gateway, Pilot isolation, approval rules,
  audit trail and takeover gate in 0.17.0.
