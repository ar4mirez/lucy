---
id: milestones
title: Milestones
status: active
version: 8
owner: ar4mirez
requirements: []
---

# Milestones

lucy is planned by implementation order and token cost, never by calendar dates
([D2](../decisions/D2-first-milestone.md)). A milestone is done when its exit tests pass, not on a
day. Token ranges are processed tokens (input plus output, about 98% cache reads), from a measured unit
of 25-55M per PR on comparable agent work.

| Order | Plan | Goal | PRs | Tokens, processed |
|---|---|---|---|---|
| m0 | [m0.md](m0.md) | Foundation: API, event store, policy engine, spec model, simulation, corpus harness, signed releases through mise, security baseline | 37-57 | 0.9-3.1B |
| m1 | [m1.md](m1.md) | One org end to end in shadow mode, then takeover with rollback | 171-247 | 4.3-13.6B |
| m2 | [m2.md](m2.md) | Full replacement, part 1: every org on lucy | 51-83 | 1.3-4.6B |
| m3 | [m3.md](m3.md) | Full replacement, part 2: owner surface; the old supervisor retired | 29-46 | 0.7-2.5B |
| m4 | [m4.md](m4.md) | Breadth, priced per item | 5-15 per item | 0.1-0.8B per item |

## Plan shape

Every milestone plan has front matter whose `requirements` list is exactly the IDs that land in it, then these
sections:

1. **Goal**: one paragraph.
2. **Scope**: the components, in build order, each with its requirement IDs.
3. **Out of scope**: what waits for a later milestone.
4. **Exit tests**: observable events, each naming the requirement IDs it proves.
5. **Security**: the STRIDE rows and checklist items this milestone closes.
6. **Open questions**: anything that needs a decision before or during the milestone.

The m0 plan also tracks its slices, one PR series each. Work a milestone in the order its plan
lists; each step leaves the tree releasable.
