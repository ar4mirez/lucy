---
id: changes-archive
title: Change history by version
status: active
version: 44
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Change history by version

[CHANGES.md](../../CHANGES.md) holds only what changed since the last release, under
`## Unreleased`. This directory holds one file per released version, so no file grows without bound.

## Rotation, at every release

1. Move the `## Unreleased` section of CHANGES.md into a new file `docs/changes/<version>.md`
   (for example `docs/changes/0.1.0.md`), retitled `# <version> (<release date>)`.
2. Give the new file front matter (`id: changes-<version>`, `status: active`, `version: 1`, the
   requirement IDs the release delivered).
3. Leave an empty `## Unreleased` section at the top of CHANGES.md.
4. Add the version to the list below, newest first.

The release runbook ([docs/runbooks/release.md](../runbooks/release.md)) runs these steps.

## Versions

- [0.27.6](0.27.6.md) (2026-12-23)
- [0.27.5](0.27.5.md) (2026-12-22)
- [0.27.4](0.27.4.md) (2026-12-20)
- [0.27.3](0.27.3.md) (2026-12-20)
- [0.27.2](0.27.2.md) (2026-12-20)
- [0.27.1](0.27.1.md) (2026-12-19)
- [0.27.0](0.27.0.md) (2026-12-19)
- [0.26.2](0.26.2.md) (2026-12-18)
- [0.26.1](0.26.1.md) (2026-12-18)
- [0.26.0](0.26.0.md) (2026-12-18)
- [0.25.1](0.25.1.md) (2026-12-18)
- [0.25.0](0.25.0.md) (2026-12-17)
- [0.24.5](0.24.5.md) (2026-12-16)
- [0.24.4](0.24.4.md) (2026-12-16)
- [0.24.3](0.24.3.md) (2026-12-15)
- [0.24.2](0.24.2.md) (2026-12-15)
- [0.24.1](0.24.1.md) (2026-12-15)
- [0.24.0](0.24.0.md) (2026-12-15)
- [0.23.0](0.23.0.md) (2026-12-10)
- [0.22.1](0.22.1.md) (2026-12-09)
- [0.22.0](0.22.0.md) (2026-12-08)
- [0.21.0](0.21.0.md) (2026-12-06)
- [0.20.0](0.20.0.md) (2026-12-06)
- [0.19.0](0.19.0.md) (2026-12-04)
- [0.18.1](0.18.1.md) (2026-12-03)
- [0.18.0](0.18.0.md) (2026-12-03)
- [0.17.1](0.17.1.md) (2026-12-03)
- [0.17.0](0.17.0.md) (2026-12-03)
- [0.16.1](0.16.1.md) (2026-12-02)
- [0.16.0](0.16.0.md) (2026-12-02)
- [0.15.0](0.15.0.md) (2026-12-02)
- [0.14.0](0.14.0.md) (2026-12-02)
- [0.13.0](0.13.0.md) (2026-12-02)
- [0.12.0](0.12.0.md) (2026-12-01)
- [0.11.0](0.11.0.md) (2026-12-01)
- [0.10.0](0.10.0.md) (2026-12-01)
- [0.9.0](0.9.0.md) (2026-11-28)
- [0.8.0](0.8.0.md) (2026-11-27)
- [0.7.0](0.7.0.md) (2026-11-27)
- [0.6.0](0.6.0.md) (2026-11-27)
- [0.5.0](0.5.0.md) (2026-11-27)
- [0.4.0](0.4.0.md) (2026-11-27)
- [0.3.0](0.3.0.md) (2026-11-26)
- [0.2.0](0.2.0.md) (2026-11-26)
- [0.1.0](0.1.0.md) (2026-11-26)
