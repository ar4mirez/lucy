---
id: changes
title: Changes
status: active
version: 136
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
- User reference pages for the lucy 0.17.0 CLI and resource configuration, plus Limitations and FAQ.
- GitHub Pages publishing for the [user documentation site](https://ar4mirez.github.io/lucy/),
  with strict builds for documentation pull requests.

### Changed

- Refreshed the offline GitHub forge fixtures from a sanitized live run and added replay
  coverage for GitHub's update-branch head mismatch response.
