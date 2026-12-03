---
id: site-home
title: Home
status: active
version: 4
owner: ar4mirez
requirements: []
---

# lucy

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

!!! warning "Early software: you can try lucy, you cannot yet give it real work"

    In **{{ lucy_release }}**, lucy can fly end to end on a local practice repository. The GitHub forge client,
    GitHub App sign-in, cleared merges and cleared pushes are built. An owner-run live test on a
    throwaway GitHub repository verified the client, App sign-in and a cleared merge. That test
    used ordinary Git credentials for its pushes. The takeover gate still prevents lucy from
    taking over real repositories in this release.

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

- **Real repository takeover is closed.** Host runners accept research without a repository and
  local fixture work. Linux supports [container placement](how-to/containers.md).
- **The walkthrough uses a stand-in reviewer.** The push gate requires a review through a
  `lucy-review` binding. lucy's tests and this walkthrough exercise that path with stand-ins.
- **macOS is not verified.** lucy releases macOS builds and tests them in CI, but the steps in these
  pages have not been run on a Mac.

More in [Limitations](limitations.md).

## Where next

- [Get started](get-started/index.md): install lucy and fly your first Flights.
- [Concepts](concepts.md): the vocabulary lucy uses everywhere.
- [How-to](how-to.md) covers common tasks with lucy {{ lucy_release }}.
- [Source and issues](https://github.com/ar4mirez/lucy) on GitHub. lucy is
  [Apache-2.0](https://github.com/ar4mirez/lucy/blob/main/LICENSE) licensed.
