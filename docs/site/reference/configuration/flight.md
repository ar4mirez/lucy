---
id: site-config-flight
title: Flight
status: active
version: 2
owner: ar4mirez
requirements: [LUCY-SPEC-012, LUCY-POL-005, LUCY-RUN-012]
---

# Flight

A Flight is a task in an Airspace. The schema requires no field inside `spec`, but lucy
dispatches only a Ready Flight: one with a goal, a Runway, a matching delivery, an autonomy
posture and an acceptance test. The table follows the
[Flight schema](https://github.com/ar4mirez/lucy/blob/main/internal/spec/schemas/lucy/v1alpha1/flight.schema.json).
See the [shared resource fields](index.md#shared-resource-fields) for the rest of the document.

| Field under `spec` | Type and bounds | Meaning |
|---|---|---|
| `shape` | `ship` or `research` | `ship` lands a change. `research` returns findings and ships nothing. A Flight without it is a `ship` Flight. |
| `goal` | String, up to 4,096 characters | What the Flight is for. |
| `runway` | String, up to 63 characters | The [Runway](runway.md) in this Airspace that the result is delivered to. |
| `delivery` | `pull-request` or `report` | `pull-request` for a `ship` Flight, `report` for a `research` Flight. |
| `autonomy` | `owner`, `green` or `client` | The Flight's posture. Needed when its Runway sets none. It can tighten the Runway's posture and never loosens it. |
| `acceptance` | String, up to 4,096 characters | What must hold for the Flight to be done. |
| `closes` | List of up to 32 distinct integers, 1–999,999,999 | Issues the Flight's pull request closes. |
| `class` | String matching `[a-z0-9][a-z0-9-]{0,31}` | Optional task class. Not accepted by lucy {{ lucy_release }}: it arrives in the next release. |

## Task class

`lucy flights` shows each Flight's class, empty when it has none. For a Flight the daemon already
flies, it shows the class recorded at dispatch: editing `class` afterwards does not change it.
`lucy flights adopt --class <class>` gives a class to a holder Flight, which has no resource.
From the next release, the takeover gate flies a Flight on a real repository only in a class lucy
holds for its Runway; a Flight with no class runs only on a local fixture. In lucy
{{ lucy_release }} the [takeover gate](../../limitations.md#repositories-and-flights) stays closed
to real repositories.

```yaml
apiVersion: lucy/v1alpha1
kind: Flight
metadata: { name: fix-login, namespace: acme }
spec:
  class: web-fix
  shape: ship
  goal: fix the login page
  runway: web
  delivery: pull-request
  autonomy: owner
  acceptance: the login test passes
```

See [Clearance and Holding](../../concepts.md#clearance-and-holding) for how postures affect approval.
