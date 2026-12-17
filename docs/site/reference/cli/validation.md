---
id: site-cli-validation
title: Checks, bench and shadow
status: active
version: 6
owner: ar4mirez
requirements: []
generated: true
---

# Checks, bench and shadow

Usage captured from lucy {{ lucy_release }}. See the [release limits](../../limitations.md) before
using these commands.

## lucy check

```text
Usage:
  lucy check [--socket <path>] <org>/<runway> [<dir>]

Runs a Runway's checks (build, test, lint, and any other stage its CodeAnalysis AdapterBinding of
type lucy-check names) in the git work tree <dir>, the current directory by default, as plain
processes: no agent drives them (LUCY-VAL-001). Each stage runs its argv with only PATH, HOME,
USER, LOGNAME, the locale, TERM, TZ and TMPDIR from your environment: no token and no socket of
lucy's reaches it. Only failures are shown: the failing stage, its exit status, the lines of its
output that say what failed (FAIL and panic lines, with their messages) and the end of its output,
in at most 40 lines and 4096 bytes.

Each stage's result is kept by the daemon, by the work tree's hash (tracked and untracked files,
not ignored ones) and the stage's own config, so a stage that passed on the same tree is not run
again (LUCY-VAL-006). A failure is never reused: the stage runs again, so a flaky one can pass. It exits 0 when no hard stage failed, 1 when one did, or when the daemon would not
keep the results (after showing the failures). A Runway without exactly one lucy-check binding in
use has no checks: lucy check says so, its pull requests wait for you, and lucy config status shows
each binding's Checks condition.
```

## lucy bench

```text
Usage:
  lucy bench import [--socket <path>] <file>
  lucy bench ls [--socket <path>] [--org <org>]
  lucy bench run [--socket <path>] [--org <org>] [--class <class>] [--limit <n>] [--retry-failed]
  lucy bench report [--socket <path>] [--org <org>]

The validation benchmark compares lucy's replay findings with recorded baseline findings from
past pull requests. You provide the import file. lucy reads the commits from its bare clone of
the Runway's repository and refuses cases with missing commits. Replay runs locally without
fetching commits, pushing, opening pull requests or changing working copies.

  import   checks the file and records each case: the same case again changes nothing, a case
           imported again can update task text, blocking labels and scoring evidence. Changes to
           task text or blocking labels make it eligible for replay again. Other changes to an
           existing case id are refused.
  ls       lists the imported cases, with their findings and how many blocked, and each case's
           replay: pending, replayed (with how many findings lucy's review made; the public-text
           lint's are separate, and review_seq identifies the review event) or failed (transient
           or deterministic, and why).
  run      replays, in the daemon's background, each case not yet replayed by this lucy in its
           current contents, or whose replay failed transiently (at most --limit, 50 at most): the
           Runway's lucy-review binding reviews it (the docs check among it) through the org's
           gateway within its daily budget, and its commit messages are linted, all on lucy's own
           clone at the case's commits. A case already queued or under replay is not queued again.
           A replay that cannot run is recorded as failed, and the case is not comparable: a
           transient failure (a spent budget, an unavailable gateway or model, a clone not ready
           yet) is replayed by the next run; a deterministic one only with --retry-failed. lucy
           bench ls shows the progress.
  report   gives each blocking catch credit for one adjudicated same-issue blocker near a scoring
           site. The class report includes misses, judgment catches and misses, same-issue
           findings below blocker, extra blockers, and replay status.
           The gate_open field reports whether a class meets the benchmark criteria. Every case
           must replay and every correctness blocker must be measurable. The replay must
           catch the required share of those findings (70% by default) and reach the minimum
           count (3 by default). The org's Airspace sets these thresholds
           (spec.bench.caughtPercent and spec.bench.minCaught). An open gate alone flies nothing:
           a real repository is dispatched only for a class lucy holds (lucy takeover), and each
           dispatch of a held class checks this gate again, suspending the class when it is shut.
```

## lucy bench import

Shows the same help as [`lucy bench`](#lucy-bench).

## lucy bench ls

Shows the same help as [`lucy bench`](#lucy-bench).

## lucy bench run

Shows the same help as [`lucy bench`](#lucy-bench).

## lucy bench report

Shows the same help as [`lucy bench`](#lucy-bench).

## lucy shadow

```text
Usage:
  lucy shadow import [--socket <path>] <file>
  lucy shadow ls [--socket <path>] [--org <org>]
  lucy shadow replay [--socket <path>] [--org <org>] [--retry-failed]
  lucy shadow report [--socket <path>] [--org <org>] [--tasks]

Shadow mode compares lucy's decisions with the existing supervisor's on the same tasks, per task
class, before lucy takes a class over (LUCY-RUN-012). lucy learns what the existing supervisor did
only from a file you give it: it fetches nothing and reads no live state.

  import   reads <file>, a versioned JSON Lines record of the existing supervisor's tasks and their
           actions (docs/tech/shadow.md), and records each task. The whole file is checked first and
           refused, naming the line, if any line is refused (an unknown field, a value out of
           bounds, anything that looks like a credential); then nothing is imported. The daemon
           then records the tasks one by one, and refuses a task of an org with no admitted
           Airspace or a task id imported before with other contents: the import stops there, and
           the tasks recorded before it stay recorded. A task imported before is unchanged, so
           importing the fixed file again records only what is new.
           Each recorded task is then replayed (below) and its verdict counted; a task not
           replayed is listed with its reason: one recorded as failed is retried only by
           replay --retry-failed, any other by replay.
  ls       lists the imported tasks by org, class and task.
  replay   replays each imported task that no replay by this lucy covers. A replay flies the task
           through lucy's Tower in simulation only (a fake forge, Pilot and clock; no network):
           the Pilot asks the recorded questions and opens the recorded pull request, and lucy's
           decisions are compared with the existing supervisor's at each question and at the end.
           It replays in batches until none remain. A task whose replay fails is recorded as
           failed and skipped, so it never holds up the rest; the command names it and exits 1,
           and the task stays not comparable, its class blocked, until its record or this lucy's
           replay engine changes or --retry-failed tries it again. If the command stops on an
           error, the tasks already replayed are kept, and running it again with the same
           flags continues.
  report   shows each task class: its tasks by verdict and the class's verdict, the worst of its
           tasks'. matching: lucy decided as the existing supervisor did. stricter: lucy left to
           you what it did on its own. different: lucy ended otherwise, without doing more on its
           own. looser: lucy would have done on its own what it did not. A looser task, one not
           replayed, or one whose replay failed (not comparable) blocks takeover of its class.
           --tasks also shows each task's points, or why its replay failed.
```

## lucy shadow import

Shows the same help as [`lucy shadow`](#lucy-shadow).

## lucy shadow ls

Shows the same help as [`lucy shadow`](#lucy-shadow).

## lucy shadow replay

Shows the same help as [`lucy shadow`](#lucy-shadow).

## lucy shadow report

Shows the same help as [`lucy shadow`](#lucy-shadow).
