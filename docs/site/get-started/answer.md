---
id: site-answer
title: Answer the Pilot
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Answer the Pilot

A decision waits until you answer it. Nothing expires it, and no agent can answer it for you.

## Log the Pilot in

The Pilot runs with a home directory of its own, so it needs a Claude login of its own.

!!! danger "macOS: read this first (not yet verified)"

    Claude Code keeps logins in your login Keychain on macOS, and this step has **not been run on
    macOS**. It may fail with a Keychain error under the walkthrough's home, or may replace the
    stored login of your everyday Claude Code (you would then log in again there). If that is not
    acceptable, skip the Flights and go to
    [check the record and clean up](finish.md#the-audit-log), where the audit commands still work.

In **D**:

```sh
H="$XDG_DATA_HOME/lucy/runner/demo/home"
(cd "$H" && HOME="$H" "$XDG_DATA_HOME/lucy/bin/claude")
```

In Claude: type `/login`, complete it in the browser (copy the URL if none opens), then `/exit`.
**Never paste a key or password into a lucy answer.**

Then answer the decision:

```sh
lucy answer greeting done
```

**You see:** `answered: greeting` and `state: dispatched`. In C: `harness account state re-asserted
in the org's home`, and run `greeting#2` starts.

## The Pilot's own question

Wait about 10 to 30 seconds, then:

```sh
lucy decisions
lucy attach 'demo/greeting#2'
```

**You see** (trimmed; a model's wording varies):

```text
DEC-0065,open,flight:demo/greeting,...,The Pilot of flight greeting asks the owner a question,answer the Pilot: lucy answer greeting <answer>
    asks: Who should the two-line greeting be addressed to? (The team | A new teammate | The world)

attached: demo/greeting#2 (flight greeting, leased); Ctrl-C detaches, the session keeps running
18:40:57 activity: "session started: claude-code 2.1.332, model claude-opus-5-5"
18:40:59 activity: tool: AskUserQuestion
18:40:59 usage: "2 input, 24 output tokens"
18:40:59 asking: Who should the two-line greeting be addressed to? (The team | A new teammate | The world)
```

`lucy attach` only watches. Closing it, or pressing `Ctrl-C`, leaves the session running. Answer in
another terminal if attach is still open:

```sh
lucy answer greeting "the lucy team"
```

**You see:** `answered: greeting` and `state: flying`; in attach, about 15 s later:

```text
18:41:32 lucy: the owner answered the question
18:41:47 output: "You said the greeting is for the lucy team:\u000A\u000AHello, lucy team, and good to be flying with you today!\u000AMay every flight land cleanly and every check pass."
18:41:47 usage: "2 input, 52 output tokens"
18:41:47 activity: session ended: success after 2 turns
18:41:47 lucy: the run finished: done
ended: done
```

Everything a Pilot writes is untrusted text, so lucy prints it escaped (`\u000A` is a line break).

## Read the report

The report appears up to a minute after the run ends:

```sh
lucy flights
lucy flights report demo/greeting
```

**You see** (trimmed):

```text
demo/greeting,research,...,reported,2,45637,$0.1923,...

report: demo/greeting (reported)
by: its research Pilot; untrusted text, escaped
  You said the greeting is for the lucy team:

  Hello, lucy team, and good to be flying with you today!
  May every flight land cleanly and every check pass.
```

Next: [a coding Flight on a fixture](fixture-flight.md).
