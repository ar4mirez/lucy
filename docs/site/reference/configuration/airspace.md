---
id: site-config-airspace
title: Airspace
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-RUN-010, LUCY-VAL-008, LUCY-VAL-011]
---

# Airspace

An Airspace defines an org. Use the same value for `metadata.name` and `metadata.namespace`.
With the [shared resource fields](index.md#shared-resource-fields) in place, each value under
`spec` is optional. The table follows the [Airspace schema](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/internal/spec/schemas/lucy/v1alpha1/airspace.schema.json).

| Field under `spec` | Type and bounds | Meaning |
|---|---|---|
| `displayName` | String, up to 128 characters | Display name in lucy. |
| `bench` | Object | Takeover benchmark thresholds. The [takeover gate](../../limitations.md#repositories-and-flights) remains closed in {{ lucy_release }}. |
| `bench.caughtPercent` | Integer, 1–100 | Percentage of blocking benchmark findings lucy must catch. Default 100. |
| `bench.minCaught` | Integer, 1–10,000 | Minimum number of blocking benchmark findings lucy must catch. Default 3. |
| `public` | Object | Public-text lint settings. |
| `public.deny` | List of up to 64 distinct strings, 2–128 characters each | Terms barred from published commits and pull request text. Matching is case-insensitive and uses whole words. |
| `supervisor` | Object | Enables proposals for Pilot questions. You give the answer. |
| `supervisor.route` | String, 1–64 characters | Gateway route for model calls. |
| `supervisor.smallModel` | String, 1–128 characters | First model asked. |
| `supervisor.largeModel` | String, 1–128 characters | Model asked when the first lacks confidence. |
| `supervisor.dailyTokens` | Integer, 1–100,000,000 | Token budget per UTC day. After it is spent, questions go directly to you. |
| `supervisor.rules` | Ordered list of up to 64 objects | The first matching rule applies before model calls. |
| `supervisor.rules[].match` | Required string, 1–512 characters | RE2 expression matched case-insensitively anywhere in the question. |
| `supervisor.rules[].propose` | String, 1–1,024 characters and at most 1,024 UTF-8 bytes | Fixed answer to propose. |
| `supervisor.rules[].owner` | Boolean, must be `true` when present | Sends the question directly to you. |

Supply all four model fields together (`route`, `smallModel`, `largeModel` and `dailyTokens`).
Model calls also require `lucy daemon --supervise`. Each rule needs exactly one of `propose` and
`owner`. Built-in rules still send sensitive questions to you.
