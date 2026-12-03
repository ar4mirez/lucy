---
id: site-get-started
title: Get started
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Get started

In about 15 minutes you will install lucy, check your machine, start it, and watch a real Claude Code
Pilot do two things:

- a **research** Flight that asks you a question and delivers a two-line report;
- a **ship** Flight on a local fixture repository that writes a file, commits it through lucy's
  runner and has it pushed into the fixture by lucy's push gate.

Everything runs in a throwaway directory, `~/lucy-demo`, with its own home, socket, database, vault
and Claude login. It does not touch any other lucy data or vault on your machine, and lucy pushes
nothing outside a bare repository you create there. The network is used to install lucy and its two
pinned tools, and to call Claude for the two Flights.

!!! danger "The review in the coding Flight is fake"

    lucy pushes only after its daemon had a model review the commit, through a gateway route to a
    public `https://` model API with a key in the vault. This walkthrough uses no API key, so it puts
    a small **stand-in reviewer** in front of its gateway that answers "no findings" without calling
    any model. The `sast` and `dependencies` checks are placeholders too. Never take its result as a
    review.

## You need

- [mise](https://mise.jdx.dev), `git`, `curl` and `python3`;
- a Claude subscription or Console account you can log in with;
- about 600 MB of disk;
- five terminals: **A** daemon, **B** gateway, **C** runner, **D** your commands, **E** the stand-in
  reviewer.

Your home directory must not itself be a git work tree: lucy refuses a database inside one.

## Linux and macOS

!!! warning "macOS: not yet verified"

    These steps were run on Linux x86_64 with lucy 0.16.1. **None of them has been run on macOS.**
    The commands are written to work on both; read the macOS note before the
    [Claude login](answer.md#log-the-pilot-in) in particular.

| | Linux | macOS (not verified) |
|---|---|---|
| Install | `mise use -g github:ar4mirez/lucy@0.16.1` | the same |
| lucy's default data | `~/.local/share/lucy` | `~/Library/Application Support/lucy` |
| lucy's default config | `~/.config/lucy` | `~/Library/Application Support/lucy` |
| lucy's default socket | `$XDG_RUNTIME_DIR/lucy/lucy.sock` | `$TMPDIR/lucy-<uid>/lucy.sock` |
| In this walkthrough | all under `~/lucy-demo` | the same |
| Container placement | exists, not used here | not available (Linux only) |
| Claude login | a file inside `~/lucy-demo` | may use your login Keychain |

## What it costs

The two Flights cost US$0.26 when measured, as Claude Code reported it with model
`claude-opus-5-5` (141,446 tokens). On a subscription that is a notional list price, not a charge.
Your account's default model may differ, and a run without a warm prompt cache would likely cost
more.

## Reading the examples

**You see** blocks and notes show output from a real run, often trimmed. Ids, times, commit hashes,
token counts and the model's wording will differ for you.

## The steps

1. [Install and preflight](install.md)
2. [First start and first decision](first-start.md)
3. [Answer the Pilot](answer.md)
4. [A coding Flight on a fixture](fixture-flight.md)
5. [Check the record and clean up](finish.md)
