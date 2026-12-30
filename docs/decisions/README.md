---
id: decisions
title: Decisions
status: active
version: 13
owner: ar4mirez
requirements: []
---

# Decisions

Architecture decision records (ADRs). Each records one decision the owner made, why, and what it changes.
Decisions are never edited away: a changed decision gets a new version with a "Revisions" entry, or a
new ADR whose front matter says `supersedes`.

| ID | Decision | Status |
|---|---|---|
| [D1](D1-language-go.md) | Go, headless, Linux and macOS | accepted |
| [D2](D2-first-milestone.md) | m1 runs one org (ar4mirez) end to end (revised) | accepted |
| [D3a](D3a-berth-sandbox.md) | berth is the org sandbox, through its API | accepted |
| [D3b](D3b-ai-sdlc-spec.md) | Adopt as much of the ai-sdlc spec as possible | accepted |
| [D3c](D3c-credential-free-workers.md) | Credential-free workers; a runtime seam for cloud orgs | accepted |
| [D4](D4-lean-validation.md) | lucy's own lean validation pipeline | accepted |
| [D5](D5-session-ownership.md) | lucy owns every session; five viewers; remote control | accepted |
| [D6](D6-licence-and-name.md) | Apache-2.0, the name lucy, credit in README and NOTICE | accepted |
| [D7](D7-distribution-mise.md) | Distribute through mise and GitHub Releases | accepted |
| [D8](D8-built-in-vs-external.md) | Built-in vs external inventory; full setup | accepted |
| [D9](D9-doc-structure.md) | Repository doc structure and doc rules | accepted |
| [D10](D10-api-json-rpc.md) | The one API is restricted JSON-RPC 2.0 with a generated OpenRPC schema | accepted |
| [D11](D11-spec-loading.md) | How lucy loads spec resources and chains its audit log | accepted |
| [D12](D12-threat-model.md) | lucy's STRIDE threat model, re-checked at every milestone exit | accepted |
| [D13](D13-run-gateway-socket.md) | A run reaches its org's gateway through a socket its runner fronts; the host serves one org | accepted |
| [D14](D14-vault-passphrase-kek.md) | The vault's org keys are wrapped under a passphrase-derived key | accepted |
| [D15](D15-scout-and-holder-flights.md) | m1 adds scout deliveries and holder flights; measured acceptance moves to m2 | accepted |
| [D16](D16-pilots-in-berth-containers.md) | Pilots for real work run only inside their org's berth container | accepted |
| [D17](D17-takeover-by-task-class.md) | lucy takes over one task class at a time, on checked evidence, and hands it back in one command | accepted |
| [D18](D18-forge-client.md) | The daemon reaches the forge through the org's gateway, with its own capability, and every write rests on a cleared decision | accepted |
| [D19](D19-resource-policy.md) | The daemon budgets dispatch and bounds sessions | accepted |
| [D20](D20-flight-routing.md) | Qualify Pilot settings per Runway and task class | accepted |
| [R1](R1-adversarial-review.md) | Adversarial architecture review, adopted in full | accepted |

## Format

Front matter: `id`, `title`, `status` (`accepted`, `superseded` or `draft`), `version`, `owner`,
`requirements` (the IDs this decision drives), `decided` (date), and `supersedes` or
`superseded_by` when they apply. Body: **Context**, **Decision**, **Consequences**, and
**Revisions** when the decision changed. D1 to D9 and R1 were made by the owner on 2026-11-26; D10 was
delegated to m0 slice 4, D11 to m0 slice 6 and D12 to m0 slice 9, each under stated rules its
Context records. D13 and D14 were made by the owner on 2026-11-27, and D15 to D18 on 2026-12-02.
