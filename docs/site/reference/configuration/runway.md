---
id: site-config-runway
title: Runway
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-POL-005, LUCY-RUN-012]
---

# Runway

A Runway defines a project or research workspace in an Airspace. All fields inside `spec` are
optional. Use `spec: {}` for research without a repository. The table follows the
[Runway schema](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/internal/spec/schemas/lucy/v1alpha1/runway.schema.json).
See the [shared resource fields](index.md#shared-resource-fields) for the rest of the document.

| Field under `spec` | Type and bounds | Meaning |
|---|---|---|
| `repository` | String, up to 512 characters | Project repository on the forge, for example `<org>/<repo>`. A Flight on a real repository needs a held class on that Runway and remote. [Takeover and handback](../../how-to/takeover.md) |
| `fixtureRemote` | String, 1–4,096 characters | Absolute path or hostless `file://` URL for a local fixture remote beneath lucy's data directory or the system temporary directory. |
| `defaultBranch` | String, up to 255 characters | Target branch for changes. Default `main`. |
| `mergeMethod` | `squash` or `merge` | Forge merge method. Default `squash`. |
| `autonomyPolicy` | String, 1–253 characters | Name of the AutonomyPolicy in this Airspace. |
| `autonomyLevel` | Integer, 0 or greater | Level in that policy. Its `guardrails.requireApproval` of `all` selects the `owner` posture. `security-critical-only` selects `green`. |
| `clientConfirms` | Boolean | When true, selects the `client` posture and requires relayed confirmation as well as your approval. |
| `bots` | List of up to 20 distinct logins, 1–100 characters each | Accounts whose pull requests targeting the default branch you can explicitly adopt, subject to the takeover gate. Matching is case-insensitive. |
| `routing` | Mapping: `default`, `settings` and optional `classes` and `raiseOnLabels` | The Pilot harness, model and effort by task class. Cheaper settings cannot be used yet. [Pilot routing](https://github.com/ar4mirez/lucy/blob/main/docs/tech/routing.md) |

Choose at most one of `repository` and `fixtureRemote`. Supply `autonomyPolicy` and
`autonomyLevel` together. A Flight can tighten the Runway's posture. See
[Clearance and Holding](../../concepts.md#clearance-and-holding) for how postures affect approval.
