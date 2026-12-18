---
id: site-config-flight
title: Flight
status: active
version: 4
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
| `class` | String matching `[a-z0-9][a-z0-9-]{0,31}` | Optional task class. Required for a Flight on a real repository. |

## Task class

`lucy flights` shows each Flight's class, empty when it has none. For a Flight the daemon already
flies, it shows the class recorded at dispatch: editing `class` afterwards does not change it.
`lucy flights adopt --class <class>` gives a class to a holder Flight, which has no resource.
The takeover gate admits a ship Flight on a real repository only when lucy holds its class for
the Runway at the recorded remote and the Flight's posture is at least as strict as the record's.
[Take over and hand back a task class](../../how-to/takeover.md)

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

## Write one without YAML

`lucy flight new` writes this file for you from flags, checked as `lucy config validate` checks it, and reloads: `--dry-run` prints the YAML, `--from-issue <n>` fills the goal, acceptance and closes from an issue, and with no `--autonomy` the Runway's posture applies. An invalid Flight, or a name in use, writes nothing and lists why. The MCP tool `flight_new` does the same. [Writing a Flight without YAML](https://github.com/ar4mirez/lucy/blob/main/docs/tech/flight-new.md)

```sh
lucy flight new --org acme --runway web --name fix-login --class web-fix \
  --goal "fix the login page" --acceptance "the login test passes"
```
