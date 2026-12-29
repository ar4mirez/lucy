---
id: site-config-reference
title: Configuration reference
status: active
version: 5
owner: ar4mirez
requirements: [LUCY-SPEC-001, LUCY-SPEC-015, LUCY-SPEC-016]
---

# Configuration reference

lucy {{ lucy_release }} reads its settings from `config.toml` and resource definitions from `resources/` inside
its [configuration directory](../../faq.md#where-does-lucy-keep-its-data). Resources use YAML or JSON,
in any file under `resources/`, except that a ResourcePolicy must be in `resources/resource-policy.yaml`.
See [Declare an org](../../how-to/declare-org.md) for an example and validation steps.

## Resource kinds

| Kind | API version | Purpose |
|---|---|---|
| [Airspace](airspace.md) | `lucy/v1alpha1` | Defines an org and its policies. |
| [Runway](runway.md) | `lucy/v1alpha1` | Defines a project or research workspace. |
| [Flight](flight.md) | `lucy/v1alpha1` | Defines a task. See your [first Flight](../../get-started/first-flight.md). |
| [AgentRole](agent-role.md) | `ai-sdlc.io/v1alpha1` | Declares a role and any additional blocked paths. |
| [AdapterBinding](adapter-binding.md) | `ai-sdlc.io/v1alpha1` | Configures a gateway, sandbox, checks or review adapter. |
| [ResourcePolicy](https://github.com/ar4mirez/lucy/blob/main/docs/tech/resource-policy.md) | `lucy/v1alpha1` | Limits concurrent work, Pilot sessions, check levels and token use. |

## Shared resource fields

| Field | Required | Value |
|---|---|---|
| `apiVersion` | Yes | Version shown for the resource kind above. |
| `kind` | Yes | Case-sensitive resource kind. |
| `metadata` | Yes | Identification mapping. |
| `metadata.name` | Yes | Name within the kind and namespace. Starts with a lower-case letter, followed by lower-case letters, digits or hyphens. At most 253 characters. |
| `metadata.namespace` | Yes | Name of the Airspace. Uses the same format and limit as `metadata.name`. An Airspace names itself; a ResourcePolicy uses `machine`. |
| `metadata.labels` | Optional | String-to-string mapping for labels. |
| `metadata.annotations` | Optional | String-to-string mapping for annotations. |
| `spec` | Yes | Configuration mapping described on the kind's page. |
| `status` | Omit | Observed state is stored in the database and shown by `lucy config status`. |

The shared fields come from the [lucy common schema](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/internal/spec/schemas/lucy/v1alpha1/common.schema.json)
and the [ai-sdlc common schema](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/internal/spec/schemas/ai-sdlc/v1alpha1/common.schema.json).
lucy's loader requires `metadata.namespace` for both API versions.

## Settings file

| Key | Value | Default |
|---|---|---|
| `you.title` | Display title, up to 64 bytes. | `"Owner"` |
| `you.name` | Display name, up to 64 bytes. | Empty |
| `remote.listen` | Comma-separated loopback or tailnet IP addresses with ports. | Remote access off |
| `telemetry.traces` | `"on"` enables traces under `traces/` in the state directory. | `"off"` |
| `telemetry.collector` | Optional loopback or tailnet IP address and port for exporting traces. | Local traces only |
