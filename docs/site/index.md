---
id: site-home
title: Home
status: active
version: 1
owner: ar4mirez
requirements: []
---

# lucy

lucy is a headless supervisor for autonomous coding agents. It is one Go binary that runs a daemon
for you, on your own machine, and keeps its state in SQLite with an append-only event log. It
dispatches agent work, supervises it, validates it and lands it, across several organisations, each
isolated in its own sandbox.

The rule behind it: **models propose, deterministic policy decides.** An agent can ask for anything;
what it actually gets to do is decided by rules in code, recorded, and, where it matters, held until
you say yes.

lucy serves one person. It names its parts after a control tower: the daemon is the **Tower**, a task
is a **Flight**, a worker agent is a **Pilot**. [Concepts](concepts.md) explains the words.

## Status

!!! warning "Early software: you can try lucy, you cannot yet give it real work"

    The current release is **0.16.1**, before 1.0. You can run it end to end on a throwaway practice
    repository. It does not yet work on your real repositories.

### What works today

Seen on Linux (x86_64) with lucy 0.16.1 and a real Claude Code Pilot:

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

- **No real GitHub pull requests or merges.** The daemon's connection to GitHub is still a stand-in
  inside lucy. It lands with slice 11c of the
  [first milestone](https://github.com/ar4mirez/lucy/blob/main/docs/milestones/m1.md). Until then a
  ship Flight ends at a branch in a local fixture.
- **No takeover of real work.** lucy refuses to dispatch, check out or push any real repository,
  whatever sandbox the org uses. Opening that, one class of work at a time, is not built.
- **Real work runs only in [berth](https://github.com/ar4mirez/berth) containers.** A runner on
  your host takes local fixture work only. Container placement exists in 0.16.1, on Linux only, but
  with takeover closed there is no real work to place in it.
- **`lucy-review` is not yet bound for real work.** lucy pushes only after a model has reviewed the
  commit, through a `lucy-review` binding on the Runway. No real repository has one, lucy's own
  tests call no real model, and the walkthrough here uses a stand-in. A review by a real model has
  not been run for these pages.
- **macOS is not verified.** lucy releases macOS builds and tests them in CI, but the steps in these
  pages have not been run on a Mac.

More in [Limitations](limitations.md) (coming soon).

## Where next

- [Get started](get-started/index.md): install lucy and fly your first Flights.
- [Concepts](concepts.md): the vocabulary lucy uses everywhere.
- [Source and issues](https://github.com/ar4mirez/lucy) on GitHub. lucy is
  [Apache-2.0](https://github.com/ar4mirez/lucy/blob/main/LICENSE) licensed.
