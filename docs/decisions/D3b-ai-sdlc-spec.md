---
id: D3b
title: "D3b: adopt as much of the ai-sdlc spec as possible"
status: accepted
version: 3
owner: ar4mirez
requirements: [LUCY-SPEC-001, LUCY-SPEC-004, LUCY-SPEC-005, LUCY-SPEC-012, LUCY-VAL-003, LUCY-VAL-007]
decided: 2026-11-26
---

# D3b: adopt as much of the ai-sdlc spec as possible

## Context

ai-sdlc (Apache-2.0) is a peer project with a declarative resource model (`Pipeline`, `AgentRole`,
`QualityGate`, `AutonomyPolicy`, `AdapterBinding`, `Decision`), a readiness gate, independent review
and signed attestations. Its spec is `v1alpha1`, a draft with no stability guarantee.

## Decision

lucy adopts as much of the spec as it can, planned parts included, with the spec
pinned at commit `b56cecaeef256644c3066fae2106af5c7eaa684a`
(https://github.com/ai-sdlc-framework/ai-sdlc/blob/b56cecaeef256644c3066fae2106af5c7eaa684a/spec/spec.md):

- its resource schemas as lucy's config format (LUCY-SPEC-001, LUCY-SPEC-004);
- the readiness check before dispatch (LUCY-SPEC-012);
- the independent reviewer, a different model family from the implementer (LUCY-VAL-003);
- signed proofs per PR (LUCY-VAL-007).

## Adoption map

36 concepts: 17 adopted, 13 adapted to lucy's model (one owner, orgs, explicit autonomy), 6 deferred.
Deferred: `Pipeline` stages (deprecated by the spec), complexity routing, `agentCard`, the priority
policy, the session hierarchy, and the Workflow document. The per-concept rows are the `SPEC`
requirements in [docs/prd/spec.md](../prd/spec.md).

## Consequences

- The spec is pinned and mapped through an internal model, so a spec bump never breaks an org
  (LUCY-SPEC-005); each later bump is its own small item.
- The vendored schemas keep their Apache-2.0 licence, with a NOTICE entry when they land.
- Autonomy is never inferred: lucy may propose a promotion, only the owner grants it.

## Open Factory Spec review

On 2026-12-15 lucy reviewed the [Open Factory Spec](https://github.com/warpdotdev/open-factory-spec)
(OFS v0.2.0) and decided to watch it without adopting it.

- lucy already loads ai-sdlc `v1alpha1` ([D11](D11-spec-loading.md)). OFS would add a second
  config format without adding a capability.
- The repository was created on 2026-12-09 and had no tags or releases at review. Warp's runtime
  uses [a separate schema version](https://github.com/warpdotdev/open-factory-spec#where-can-i-use-the-open-factory-spec).
- OFS supports worker access to named secrets or ambient harness credentials, MCP servers, outbound
  network access and federated cloud roles ([spec §§4 and 5.1](https://github.com/warpdotdev/open-factory-spec/blob/main/SPEC.md#4-inheritance--override-semantics),
  [harness auth schema](https://github.com/warpdotdev/open-factory-spec/blob/main/schemas/common.schema.json),
  [factory docs](https://github.com/warpdotdev/open-factory-spec/blob/main/docs/factory.md#overview)).
  lucy keeps Pilots credential-free in berth containers. The runner adds a capability token to
  requests through the [gateway socket](../../SECURITY.md#capability-tokens).

lucy already handles explicit human gates through Holding and
[Decision resources](../tech/policy.md). Follow-up ideas are
[advisory scoring of sampled runs](https://github.com/ar4mirez/lucy/issues/216) and
[comparing configurations on commit-pinned tasks](https://github.com/ar4mirez/lucy/issues/215).
Reviewer model comparison is available. Harness comparison remains open.

### Looked again on 2026-12-28

[Glass Factory](https://github.com/vosbek/glass-factory) meets the original second-runtime trigger.
Its repository was created on 2026-12-11, before the review. Almost all commits are from one
contributor, and it has no releases. OFS still has no tags or releases, its repository lists three
contributors, and [the roles, capabilities and credentials proposal](https://github.com/warpdotdev/open-factory-spec/issues/3)
is still open. All three reasons above still hold, so lucy continues to watch OFS without adopting it.

Look again if OFS publishes a tagged release, the upstream proposal lands, or a runtime other than
Warp's has its own release or more than one maintaining party.
