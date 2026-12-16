---
id: site-home
title: Home
status: active
version: 6
owner: ar4mirez
requirements: []
---

# lucy

**New here? [Start here](get-started/start-here.md):** install, model access, a first run, the TUI
and remote use, on one page.

lucy is a headless supervisor for autonomous coding agents. It is one Go binary that runs a daemon
for you, on your own machine, and keeps its state in SQLite with an append-only event log. It
dispatches research Flights and validates coding Flights on local fixture repositories. The Tower
tracks each Airspace's work and credentials separately.

The rule behind it: **models propose, deterministic policy decides.** An agent can ask for anything;
what it actually gets to do is decided by rules in code, recorded, and, where it matters, held until
you say yes.

lucy serves one person. It names its parts after a control tower: the daemon is the **Tower**, a task
is a **Flight**, a worker agent is a **Pilot**. [Concepts](concepts.md) explains the words.

## Status

!!! warning "Early software with limited live use"

    The walkthrough for **{{ lucy_release }}** flies end to end on a local practice repository.
    An owner-run test on a throwaway GitHub repository verified App sign-in and a cleared merge.
    That test used ordinary Git credentials for pushes.

lucy supports takeover and handback by ship task class. No class is taken over by default.
Live takeover requires your explicit approval, unblocked shadow evidence, an open benchmark
gate with cases replayed using a Runway's review binding, and a Sandbox binding that opens.
Each Runway must name a repository with required checks reported by the forge, and the
takeover posture must be at least as strict as the Runway's.
[Take over and hand back a task class](how-to/takeover.md)

### What works today

Verified on Linux x86_64 with lucy {{ lucy_release }} and a Claude Code Pilot.

- installing through [mise](https://mise.jdx.dev), with a checksum, a build attestation and a
  signature you can verify;
- `lucy preflight`, which installs the pinned tools lucy runs and checks your machine;
- the daemon, an org's credential gateway and encrypted vault, and a runner on your machine;
- a **research** Flight: the Pilot asks you a question, you answer it, and it delivers a report;
- a **ship** Flight on a **local fixture** repository: the Pilot writes a file, lucy commits it,
  runs the checks, and its push gate pushes a branch into the fixture. The model review in that
  walkthrough was a stand-in that reviews nothing (see below);
- decisions that wait for you, and a terminal dashboard (`lucy tui`);
- a signed proof of the push, and a hash-chained audit log you can export and verify.

[Get started](get-started/index.md) walks through all of it.

### What does not work yet

- **The walkthrough uses a stand-in reviewer.** The push gate requires a review through a
  `lucy-review` binding. lucy's tests and this walkthrough exercise that path with stand-ins.
- **macOS is not verified.** lucy releases macOS builds and tests them in CI, but the steps in these
  pages have not been run on a Mac.

More in [Limitations](limitations.md).

## Where next

- [Start here](get-started/start-here.md): the short path to a first Flight.
- [Get started](get-started/index.md): install lucy and fly your first Flights.
- [Concepts](concepts.md): the vocabulary lucy uses everywhere.
- [How-to](how-to.md) covers common tasks with lucy {{ lucy_release }}.
- [Source and issues](https://github.com/ar4mirez/lucy) on GitHub. lucy is
  [Apache-2.0](https://github.com/ar4mirez/lucy/blob/main/LICENSE) licensed.
