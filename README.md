---
id: readme
title: lucy
status: active
version: 35
owner: ar4mirez
requirements: [LUCY-REPO-001, LUCY-REPO-006]
---

# lucy

lucy is a supervisor for coding agents that runs on your own machine. You describe a task, a
Claude Code agent works on it, and lucy decides what that agent is allowed to do. It records
everything, and asks you when a decision is yours.

**New here? [Start here](https://ar4mirez.github.io/lucy/get-started/start-here/):** install, give
the agent model access, and run your first task.

## In 60 seconds

1. You write a task, a **Flight**, in a YAML file: a goal, where the result goes, how much lucy may
   do without you, and how you will know it is done.
2. lucy's daemon starts an agent, a **Pilot**, on your machine or in a
   [berth](https://github.com/ar4mirez/berth) container for that organisation.
3. The Pilot asks when it is unsure. You answer from the CLI, the dashboard, your phone or Claude
   chat.
4. For a code change, lucy runs your checks and a model review, then pushes the run's own branch
   and signs a proof of what happened.

Models propose; deterministic policy decides every privileged action. Silence approves nothing.

**What works today:** research tasks; code changes on a practice repository on your disk; a
dashboard, CLI, remote devices and MCP. Working on a repository on GitHub is opt-in and needs
evidence from earlier work first. Read the
[limitations](https://ar4mirez.github.io/lucy/limitations/) before you plan around it.

## Documentation

| I want to | Read |
|---|---|
| Install and run a first task | [Start here](https://ar4mirez.github.io/lucy/get-started/start-here/) |
| Use it day to day | [Everyday commands](https://ar4mirez.github.io/lucy/using/cli/) |
| Look up a setting | [Configuration reference](https://ar4mirez.github.io/lucy/reference/configuration/) |
| Fix a problem | [Troubleshooting](https://ar4mirez.github.io/lucy/troubleshooting/) |
| Build, test and contribute | [Developer guide](docs/site/developer.md) |
| Understand the design | [PRODUCT.md](PRODUCT.md), [TECH.md](TECH.md), [GLOSSARY.md](GLOSSARY.md), [docs/](docs/requirements.md) |
| Report a vulnerability | [SECURITY.md](SECURITY.md) |

lucy is released for Linux and macOS (amd64 and arm64). Each release is signed and attested:
[verifying a release](docs/runbooks/verify-release.md). Changes since the last one are in
[CHANGES.md](CHANGES.md).

## Non-goals

lucy will not:

- emulate a terminal: a terminal multiplexer, `lucy attach` or a browser widget display sessions;
- serve a team: it serves one owner, so there is no SSO or multi-user tenancy;
- let a model authorize anything privileged: merges, destructive operations, credential use and
  cross-org access are decided by deterministic policy;
- absorb the tools its agents use, or the berth sandbox: they stay separate, managed products
  behind a sharp provider boundary;
- expose anything publicly by default: the API listens on loopback and the tailnet only;
- support Windows, or ship a Kubernetes provider before a cloud org needs one.

## Acknowledgements

lucy is a from-scratch rewrite that takes the learnings of the tools it replaces. It is informed by:

- [firstmate](https://github.com/kunchenguid/firstmate), [treehouse](https://github.com/kunchenguid/treehouse)
  and [no-mistakes](https://github.com/kunchenguid/no-mistakes) by Kun Chen (MIT): the supervision
  contract, the worktree pool and the validation pipeline that lucy's designs learn from;
- the [AXI](https://github.com/kunchenguid/axi) agent-interface conventions by Kun Chen (MIT), which
  lucy's CLI follows;
- the [ai-sdlc](https://github.com/ai-sdlc-framework/ai-sdlc) specification (Apache-2.0), whose
  resource model, readiness check, independent review and signed proofs lucy adopts;
- [berth](https://github.com/ar4mirez/berth), the org sandbox lucy drives, and
  [Agent Substrate](https://github.com/agent-substrate/substrate), whose credential-free sandbox
  pattern lucy follows.

No code from these projects is copied today; [NOTICE](NOTICE) lists attributions and will carry the
notice for anything adopted verbatim.

## Licence

[Apache-2.0](LICENSE). Copyright 2026 the lucy authors.
