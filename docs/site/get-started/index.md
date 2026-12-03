---
id: site-get-started
title: Get started
status: active
version: 2
owner: ar4mirez
requirements: []
---

# Get started

In about 15 minutes you will install lucy, check your machine, start it, and watch a real Claude Code
Pilot do two things:

- a **research** Flight that asks you a question and delivers a two-line report;
- a **ship** Flight on a local fixture repository that writes a file, commits it through lucy's
  runner and has it pushed into the fixture by lucy's push gate.

The Linux walkthrough runs in a fresh temporary directory with its own home directories, socket,
database and vault. The Pilot uses a separate Claude login. lucy pushes to a bare repository you
create there. The network is used to install lucy and its pinned tools and to call Claude for the
two Flights.

!!! danger "The review in the coding Flight is fake"

    lucy pushes only after its daemon had a model review the commit, through a gateway route to a
    public `https://` model API with a key in the vault. This walkthrough uses no API key, so it puts
    a small **stand-in reviewer** in front of its gateway that answers "no findings" without calling
    any model. The `sast` and `dependencies` checks are placeholders too. Never take its result as a
    review.

## You need

- [mise](https://mise.jdx.dev) 2026.10.19 or newer, `git`, `curl` and `python3`;
- a container runtime for the preflight inventory check;
- a Claude subscription or Console account you can log in with;
- about 600 MB of disk;
- five terminals: **A** daemon, **B** gateway, **C** runner, **D** your commands, **E** the stand-in
  reviewer.

Your home directory must not itself be a git work tree: lucy refuses a database inside one.

## Linux and macOS

!!! warning "macOS: not yet verified"

    The walkthrough was exercised on Linux x86_64 with lucy {{ lucy_release }}. macOS binaries
    are available for install, and the Pilot login and walkthrough are verified on Linux only.

| | Linux | macOS (not verified) |
|---|---|---|
| Install | [mise install instructions](install.md) | the same |
| lucy's default data | `~/.local/share/lucy` | `~/Library/Application Support/lucy` |
| lucy's default config | `~/.config/lucy` | `~/Library/Application Support/lucy` |
| lucy's default socket | [Runtime directory](../faq.md#where-does-lucy-keep-its-data) | the same |
| Container placement | available | Linux only |
| Claude login | Pilot home in the demo directory | may use your login Keychain |

## What it costs

Claude Code reports estimated costs for the two Flights. Your account's model, prompt cache and
billing can change the cost. Use your provider's billing records for actual charges.

## Reading the examples

**You see** blocks and notes show output from a real run, often trimmed. Ids, times, commit hashes,
token counts and the model's wording will differ for you.

## The steps

1. [Install and preflight](install.md)
2. [First start and first decision](first-start.md)
3. [Answer the Pilot](answer.md)
4. [A coding Flight on a fixture](fixture-flight.md)
5. [Check the record and clean up](finish.md)
