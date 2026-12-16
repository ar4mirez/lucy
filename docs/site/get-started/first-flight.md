---
id: site-first-flight
title: Run your first Flight
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Run your first Flight

A **Flight** is a task. This one is **research**: the Pilot asks you a question, you answer, and
it writes a short report. It needs no repository.

You need [lucy installed](install.md) and the [host Pilot logged in](model-access.md#log-the-host-pilot-in).

## 1. Describe the org and the task

lucy reads YAML files from its `resources/` directory. Save this one:

```sh
LUCY_CONFIG="${XDG_CONFIG_HOME:-$HOME/.config}/lucy"
(umask 077; mkdir -p "$LUCY_CONFIG/resources")
cat > "$LUCY_CONFIG/resources/acme.yaml" <<'YAML'
apiVersion: lucy/v1alpha1
kind: Airspace
metadata: {name: acme, namespace: acme}
spec: {displayName: Acme}
---
apiVersion: lucy/v1alpha1
kind: Runway
metadata: {name: desk, namespace: acme}
spec: {}
---
apiVersion: lucy/v1alpha1
kind: Flight
metadata: {name: hello, namespace: acme}
spec:
  shape: research
  runway: desk
  delivery: report
  autonomy: owner
  goal: >-
    Write a greeting of two lines. First ask the owner, with your question tool, who it is for.
    Then report the two lines as your final answer.
  acceptance: The report is two lines that greet the person the owner named.
YAML
lucy config validate
```

**You see:** `result: all 3 valid`.

| Resource | What it is |
|---|---|
| `Airspace` | Your organisation |
| `Runway` | A place work is delivered to. An empty one is for research |
| `Flight` | The task: a goal, a delivery, an autonomy level and an acceptance test |

## 2. Start lucy

Open two terminals and leave both running.

**Terminal 1**, the daemon:

```sh
lucy daemon --dispatch
```

**You see** `flight dispatched` for `acme/Flight/hello`, then `lucy daemon serving`. Without
`--dispatch` the daemon loads your Flights and starts none.

**Terminal 2**, the runner, which starts Pilots:

```sh
lucy runner --org acme --harness claude-code
```

**You see** `lucy runner started`.

## 3. Watch and answer

**Terminal 3:**

```sh
lucy flights
lucy questions
```

`lucy flights` shows `acme/hello`. After a few seconds `lucy questions` shows what the Pilot
asks. Answer it with your own words:

```sh
lucy answer hello "the whole team"
```

**You see** `answered: hello`.

??? question "lucy asks you to log in instead"

    If `lucy decisions` says the org's home has no login, finish
    [the host login](model-access.md#log-the-host-pilot-in), then run `lucy answer hello done`.
    The next run is `acme/hello#2`.

## 4. Read the result

The report appears within a minute of the run ending.

```sh
lucy flights
lucy flights report acme/hello
lucy events --run 'acme/hello#1'
```

**You see** the Flight's state change to `reported`, then the two lines, marked as untrusted text
an agent wrote. `lucy events` lists what happened during the run, including token use.

For a live view of everything, run `lucy tui` ([the dashboard](../using/tui.md)).

## 5. Stop

Press `Ctrl-C` in terminal 2, then in terminal 1. To run another task, add a `Flight` with a new
name and run `lucy config reload` while the daemon is up. A finished Flight's name is not reused.

Next: [run a coding Flight](coding-flight.md).
