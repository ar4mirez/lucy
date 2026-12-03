---
id: site-config-agent-role
title: AgentRole
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-SPEC-015]
---

# AgentRole

lucy bundles the roles `supervisor`, `worker`, `researcher` and `reviewer`. To add blocked paths
to one of them, give your AgentRole that `metadata.name` in your Airspace. lucy combines its
built-in blocked paths with the role's additions. Restart the daemon to apply a changed list.

These fields come from the [AgentRole schema](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/internal/spec/schemas/ai-sdlc/v1alpha1/agent-role.schema.json).
See the [shared resource fields](index.md#shared-resource-fields) for the rest of the document.
The schema accepts portability fields as well as lucy's active setting. In {{ lucy_release }}, lucy uses
`constraints.blockedPaths` for role policy. The other fields cannot grant tools or change merge policy.

| Field under `spec` | Required | Schema value |
|---|---|---|
| `role` | Yes | String. Role title. |
| `goal` | Yes | String. Role objective. |
| `tools` | Yes | Nonempty list of tool identifiers as strings. |
| `backstory` | Optional | String. Role context. |
| `constraints` | Optional | Object. Operational limits. |
| `constraints.blockedPaths` | Optional | List of path globs relative to the checkout. lucy denies writes and deletes that match. |
| `constraints.maxFilesPerChange` | Optional | Integer, at least 1. |
| `constraints.requireTests` | Optional | Boolean. |
| `constraints.allowedLanguages` | Optional | List of strings. |
| `constraints.blockedActions` | Optional | List of shell command patterns. |
| `constraints.requireHumanApproval` | Optional | List of action categories. |
| `constraints.requireStory` | Optional | Boolean. |
| `constraints.requireTokenUsage` | Optional | Boolean. |
| `handoffs` | Optional | List of handoff objects. Each requires a `target` and `trigger` string. An optional `contract` requires a `schema` string and accepts a `requiredFields` list of strings. |
| `skills` | Optional | List of skill objects. Each requires an `id` and `description` string. A skill can add `tags` and `examples` with `input` and `output` strings. |
| `agentCard` | Optional | Object with required `endpoint` URI and `version` string, plus optional `securitySchemes`. |
| `modelSelection` | Optional | Object with `rules`, `budgetPressure` and `fallbackChain` lists. |
| `designSystem` | Optional | Object with a required `binding` string and optional `contextStrategy`, `contextStrategyOverride` and `componentCreationPolicy` values. |
| `scope` | Optional | `platform`, `soul` or `tenant`. |
| `soulBindings` | Optional | List of strings. |
| `governance` | Optional | Object. The linked schema lists its portability settings. |

See [Declare an org](../../how-to/declare-org.md) for a working role definition.
