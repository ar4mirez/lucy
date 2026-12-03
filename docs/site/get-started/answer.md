---
id: site-answer
title: Answer the Pilot
status: active
version: 2
owner: ar4mirez
requirements: []
---

# Answer the Pilot

A Pilot's question waits for your answer. A timeout never answers it.

## Log the Pilot in

The Pilot runs with a home directory of its own, so it needs a Claude login of its own.

!!! warning "Use Linux for this walkthrough"

    Claude Code may use your login Keychain on macOS. The Pilot login and separate account
    setup in this walkthrough were verified on Linux x86_64.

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

**You see** `answered: greeting` and `state: dispatched`. Terminal C logs
`harness account state re-asserted in the org's home` when `greeting#2` starts.

## The Pilot's own question

Run `lucy decisions` until the Pilot's question appears. Use the Runs view in `lucy tui` to
confirm the run ID before attaching.

```sh
lucy decisions
lucy attach 'demo/greeting#2'
```

**You see** (trimmed; a model's wording varies):

```text
DEC-0049,open,flight:demo/greeting,2026-12-03T16:32:54Z,The Pilot of flight greeting asks the owner a question,answer the Pilot: lucy answer greeting <answer>
    asks: Who should the two-line greeting be for? (The whole team | A new teammate)

attached: demo/greeting#2 (flight greeting, leased); Ctrl-C detaches, the session keeps running
11:32:52 activity: "session started: claude-code 2.1.332, model claude-opus-5-5"
11:32:54 activity: tool: AskUserQuestion
11:32:54 usage: "2 input, 24 output tokens"
11:32:54 asking: Who should the two-line greeting be for? (The whole team | A new teammate)
```

`lucy attach` only watches. Closing it, or pressing `Ctrl-C`, leaves the session running. Answer in
another terminal if attach is still open:

```sh
lucy answer greeting "the lucy team"
```

**You see** `answered: greeting` and `state: flying`. When the run ends, attach shows the
Pilot's output and outcome.

```text
11:32:54 lucy: the owner answered the question
11:33:00 activity: the Pilot repeated a question the owner answered
11:33:02 output: "Hello, lucy team, and welcome to a new day of flights!\u000AThank you for all the care you put into every launch."
11:33:02 activity: session ended: success after 2 turns
11:33:02 lucy: the run finished: done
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
demo/greeting,research,True (Ready),True (InFlight),reported,2,45726,$0.0427,...

report: demo/greeting (reported)
by: its research Pilot; untrusted text, escaped
  Hello, lucy team, and welcome to a new day of flights!
  Thank you for all the care you put into every launch.
```

Next: [a coding Flight on a fixture](fixture-flight.md).
