---
id: site-concepts
title: Concepts
status: active
version: 5
owner: ar4mirez
requirements: []
---

# Concepts

lucy names its parts after a control tower. These are the words the docs, the command line and every
other surface use. The right-hand column is the neutral id the same thing has in code, the API,
policy and the event log. Ids never change with display text, so recorded decisions stay comparable.

The definitions come from lucy's
[glossary](https://github.com/ar4mirez/lucy/blob/main/GLOSSARY.md). Some name parts that are not
complete yet; [what works today](index.md) and [Limitations](limitations.md) say which.

## The terms

| Term | Means | In code, API and policy |
|---|---|---|
| **Owner** | The human in charge: decides, grants postures, answers holding decisions, steers. lucy serves one owner. The display title is [configurable](#your-title) | role `owner`, input source `owner`, posture `owner`, approval `owner` |
| **Tower** | The main daemon, `lucy daemon`: the control plane that supervises everything and runs the policy engine | role `daemon` |
| **Approach** | The supervisor for one Airspace. In this release it can propose answers to Pilot questions | role `supervisor` |
| **Airspace** | An org with its own credentials, postures and Runways. Linux supports container placement | `org` |
| **Runway** | A repository or a repository-free research workspace in an Airspace | `project` |
| **Pilot** | A worker agent flying one flight: a ship worker, a researcher or a reviewer | roles `worker`, `researcher`, `reviewer` |
| **Flight** | A task: a goal, a delivery path, an autonomy level and an acceptance test. A *ship* Flight produces a change and ends at a pushed branch or a pull request. A *research* Flight delivers a report | `task` |
| **Clearance** | A policy engine decision: cleared, denied or holding, with its rule, reason and rule set version | `policy.decision` event; outcome `cleared`, `denied`, `holding` |
| **Holding** | Waiting on the owner: the action is cleared only once the owner approves that exact action under the same facts | outcome `holding` |
| **Grounded** | A flight that is blocked or cancelled | task state |
| **Pre-flight check** | The validation pipeline a change passes before it may land | validation stages |
| **Flight log** | The signed proof of what a flight did and how it was validated | signed proof |
| **Takeoff** | A merge, or a release | action kind `merge`; a release tag |

## How they fit

You are the **owner**. The **Tower** runs on your machine. Each org has an **Airspace** with its own credentials and rules. A **Runway** identifies a
repository or a research workspace within it. You
describe work as a **Flight**, and a **Pilot** flies it. What a Pilot asks to do is decided by
policy as a **Clearance**; what needs you is **holding**.

### Flights

A Flight is dispatched only when it states all four of a goal, a delivery path (a Runway and a
delivery), an autonomy level and an acceptance test. `lucy flights` shows whether each is ready, and
what lucy is doing with it.

### Clearance and holding

Models request; deterministic policy decides every privileged action. A timeout never approves
anything. The autonomy level of a Flight is a merge **posture**. These rules govern merge approvals when
merge is available.

| Posture | Merges |
|---|---|
| `owner` (default) | Only on your explicit word |
| `green` | Green pull requests, except the things that always need you |
| `client` | Only after the client confirms and you relay it |

Some things need you in every posture, among them destructive or irreversible changes,
security-sensitive changes, production, billing, credentials, data migrations, access across orgs
and real trade-offs.

`lucy decisions` lists what waits on you. A Pilot's question is settled with `lucy answer`, a merge
that holds with `lucy approve`. A merge on a real repository also requires a held class on
the Flight's Runway and remote. [Work on a real repository](how-to/takeover.md)

### Pre-flight check, Flight log and Takeoff

Before a change may leave a run, it passes the **Pre-flight check**: the Runway's own checks and a
model review. lucy then records the **Flight log**, a signed proof of the commit, its checks, the
review and the push decision, which `lucy proof show <org>/<run>` prints. **Takeoff** is the merge
or release itself.

The Pre-flight check is not the `lucy preflight` command. `lucy preflight` sets your machine up:
it installs the tools lucy runs, `--check` checks them and your machine, and `--repair` repairs what
lucy owns.

## Your title

Inside lucy the human role is always `owner`. What lucy shows you is a display title, "Owner" unless
you choose another, and an optional name. Both live in the `[you]` section of `config.toml`:

```toml
[you]
title = "Commander"   # how lucy refers to you; default "Owner"
name = "Ada"          # optional; shown with the title, as "Ada (Commander)"
```

The file is `$XDG_CONFIG_HOME/lucy/config.toml` when `XDG_CONFIG_HOME` is set, else
`~/.config/lucy/config.toml` on Linux and `~/Library/Application Support/lucy/config.toml` on macOS.

The title is used only when text is shown to you: command line and dashboard output, chat replies
and holding messages ("holding: waiting on the Commander"). Events, policy decisions and API fields
keep the id `owner`, so changing the title never changes a record. `lucy status` shows the current
setting as `you:`.
