---
id: site-cli-flights
title: Flights and decisions
status: active
version: 5
owner: ar4mirez
requirements: []
generated: true
---

# Flights and decisions

Usage captured from lucy {{ lucy_release }}. See the [release limits](../../limitations.md) before
using these commands.

## lucy flights

```text
Usage:
  lucy flights [--socket <path>] [--json]
  lucy flights report [--socket <path>] <org>/<flight>
  lucy flights adopt [--socket <path>] [--class <class>] <org>/<runway> <pull-request>

Lists every Flight the daemon loaded, by org and name: its shape, whether it is ready, whether the
Tower flies it, the Tower's state of it and its task class, empty when it has none: the class its
dispatch recorded for a Flight the Tower flies, else its config's spec.class. runs is how many
runs, one per Pilot generation, the Flight has had; tokens (every kind, cache included) and cost
(in US dollars, as each harness reported it: untrusted) are summed over all of those runs. --json
prints each as the spec's
BacklogTask document (the front matter of a backlog task), one JSON object per line, checked
against the vendored schema: id is org/name, title its goal, status the Tower's state or ready or
not ready, dispatchable whether it is ready, blocked why a ready one is not dispatched, class its
task class ("" when none).

report prints a reported research Flight's report: what its Pilot found. It is untrusted text an
agent wrote, at most 16 KiB, printed line by line with every control or invisible character
escaped (\uXXXX) and a backslash doubled, so it can neither move the cursor nor pass for lucy's
own output. Exits 1 when the Flight has no report.

adopt makes a pull request lucy did not open a holder flight, adopt-<org>-<runway>-<pull-request>: only
one a bot the Runway names under spec.bots opened onto the Runway's default branch, and only when
the daemon dispatches (--dispatch) and its takeover gate lets the Runway through. The flight has no
Pilot. The Tower watches the pull request as its own, under the Runway's posture, and merges it
only on a cleared decision of its exact head, lucy's proof included. lucy never adopts one on its
own. lucy flights lists it with shape hold. --class records its task class: a lower-case letter or
digit, then up to 31 lower-case letters, digits or '-'.
```

## lucy flights report

Shows the same help as [`lucy flights`](#lucy-flights).

## lucy flights adopt

Shows the same help as [`lucy flights`](#lucy-flights).

## lucy flight new

```text
Usage:
  lucy flight new --org <org> --runway <runway> [--name <name>] [--goal <text>] [--acceptance <text>]
                  [--class <class>] [--closes <n>[,<n>...]] [--autonomy owner|green|client]
                  [--delivery pull-request|report] [--shape ship|research] [--from-issue <n>]
                  [--dry-run] [--socket <path>]

new writes a Flight resource into the daemon's config directory, as
<org>/flights/<name>.yaml, and reloads the config: no hand-written YAML. The daemon builds the
YAML from the flags and checks the directory with the new file in it as lucy config validate does.
It writes the file only when nothing in the directory is refused, the Flight is Ready, and its
name is free: no other Flight, in any org, has it, the Tower flies or flew no flight of that name,
and no file is at its path. Otherwise it writes nothing, lists why and exits 1. The write is
recorded as config.flight_created under your name, and the reload follows it at once.

  --org         the airspace (org): the Flight's namespace
  --runway      the Runway, in the org, the result is delivered to
  --name        the Flight's name; by default issue-<n>, from --from-issue, or from --closes when
                it names one issue
  --goal        what it is for, up to 4096 characters
  --acceptance  its acceptance test, up to 4096 characters
  --class       its task class: a lower-case letter or digit, then up to 31 lower-case letters,
                digits or '-'
  --closes      the issues its pull request closes; repeat it or give a comma-separated list
  --autonomy    owner, green or client. By default the Runway's posture applies: the file states
                none of its own. It may only tighten the Runway's posture, never loosen it; a
                Runway that sets no posture needs one here.
  --delivery    pull-request (the default) or report: the one the shape needs
  --shape       ship (the default) or research; research delivers a report
  --from-issue  an issue of the Runway's repository, read through the org's forge: its title and
                body (without its acceptance section) fill --goal, the text under its first
                heading that starts with Acceptance fills --acceptance, and the issue fills
                --closes, each only when not given. Issue text is the forge's, untrusted, and
                becomes the Pilot's goal: read it with --dry-run first.
  --dry-run     print the YAML on stdout and write nothing; problems go to stderr (exit 1)

Exits 0 when the Flight is written and the reload applied, or a dry run found nothing wrong; 1 when
it was refused (nothing written) or the reload that followed did not apply; 2 on a usage error.

Requires decide scope, as lucy answer, lucy approve and lucy cancel do.
```

## lucy questions

```text
Usage:
  lucy questions [--socket <path>]

Lists the Pilots' open questions, as the Tower records them: each flight that is asking, with
its airspace and runway, when it started asking and its question, oldest first. A Pilot has no
other way to reach you. Answer one with `lucy answer`.

The questions come from the flights the daemon's hosted Tower flies; it dispatches Ready Flights
only when the daemon was started with --dispatch.
```

## lucy answer

```text
Usage:
  lucy answer [--socket <path>] <flight> <answer>...
  lucy answer [--socket <path>] <flight> --accept-proposal <proposal>

Answers a flight's open question. The Tower relays the answer to its Pilot, through the runner's
heartbeat, and the log keeps only the answer's digest. The words after the flight are the answer.
--accept-proposal answers with the supervisor's proposed answer, which lucy questions shows beside
the question with the proposal to name, for example p12.0123456789abcdef: it is then your answer,
recorded as yours. It is refused when the question or its proposal changed since lucy questions
showed it. A supervisor's proposal alone never reaches the Pilot.

Only a flight that is asking can be answered.
```

## lucy decisions

```text
Usage:
  lucy decisions [--socket <path>] [--all] [--json]
  lucy decisions ack [--socket <path>] <id>

Lists the decisions that wait on you, oldest first: a Pilot's question (settle it with lucy
answer), a merge that holds for your approval (lucy approve) and an operation on an org's
container that holds until you confirm the sessions it stops (lucy sandbox confirm). Each is
projected from the event log; only your recorded word closes one, nothing expires it and no agent
can answer it. --all lists the answered, superseded and archived ones too. --json prints each as
the spec's Decision resource (ai-sdlc.io/v1alpha1, RFC-0035), one JSON object per line.

A report that lucy reopened an issue, which a flight's merge closed though the flight did not name
it, waits for your acknowledgement: lucy decisions ack DEC-NNNN records your word on the flight
and closes the report; it changes nothing else.
```

## lucy decisions ack

Shows the same help as [`lucy decisions`](#lucy-decisions).

## lucy approve

```text
Usage:
  lucy approve [--socket <path>] <flight>

Approves, as you, the merge a flight holds for. The Tower asks the policy engine again with your
approval, bound to the facts it holds now, so an approval lapses when the pull request's head or
base moves. lucy decisions lists the merges that wait on you.
```

## lucy merge

```text
Usage:
  lucy merge [--socket <path>] <flight>

Asks the Tower to decide a flight's merge now, on facts it reads afresh from the forge. It goes
through lucy's one merge function: every gate and rule applies as on any step (green checks, the
signed proof of the exact head, closing references, the posture and your approvals), so it never
merges what lucy would otherwise refuse; it only decides sooner. The forge merges only on the
Tower's order from a recorded cleared decision. It prints the decision and the flight's state.
```

## lucy takeover

```text
Usage:
  lucy takeover [--socket <path>] <org> <class> --repo <runway>... --reason <text> [--posture <posture>] [--shape <shape>]
  lucy takeover ls [--socket <path>] [--org <org>] [--json]

lucy takes over one ship task class of an org at a time, on evidence the daemon checks itself, and
only on your word (D17). The record is kept in lucy's event log, and the takeover gate reads it: a
Flight on a real repository is dispatched only when its spec.class is held for its Runway at the
recorded remote, under a posture no looser than the record's. A suspended class gets no new
dispatch and no merge, but its flights in flight go on; a handed-back class gets nothing.

  takeover  records that lucy holds <class> of <org> on the Runways named by --repo (repeat it for
            each Runway), with --reason saying why. --posture is the ceiling a flight of the
            class merges under (owner when absent; green or client); --shape is the class's shape
            (ship when absent). It is refused, with every failing check listed and nothing
            recorded, when: the org has no admitted Airspace; the shape is not ship (research and
            holder classes are not taken over); lucy holds the class already; the shadow class is
            blocked or has no task (lucy shadow report); the bench gate is shut or has no case of
            the class (lucy bench report); the org has no Sandbox binding that opens; a Runway is
            not configured, names no repository (a local fixture) or its remote does not resolve;
            the posture is looser than a Runway's; or a Runway's forge reports no required checks
            on its branch. A suspended or handed-back class may be taken again, which checks the
            evidence again. It needs the admin scope, which no paired device holds.
  ls        lists the records: each org and class, its state (held, suspended or handed_back),
            posture, Runways, who took it and when. --json writes the record as its versioned
            contract, which the existing supervisor reads before it queues a task: it skips a class
            that is held or suspended.
```

## lucy takeover ls

Shows the same help as [`lucy takeover`](#lucy-takeover).

## lucy handback

```text
Usage:
  lucy handback [--socket <path>] <org> <class> [--json]
  lucy --remote <name> handback <org> <class> [--json]

Give back a class lucy held. The daemon grounds its flights and keeps any unlanded slots.
The hand-off table lists each flight's state, branch, pushed head, pull request and unpushed
slots. Use --json to print the same data as JSON. A repeat prints the original table.
Requires decide or admin scope.
```
