---
id: tech-harness
title: Harness adapters
status: active
version: 12
owner: ar4mirez
requirements: [LUCY-RUN-002, LUCY-RUN-003, LUCY-RUN-008, LUCY-RUN-011, LUCY-RUN-013, LUCY-VAL-002]
---

# Harness adapters

How a runner drives an agent harness (TECH.md section 6). The seam is `internal/harness`; the
Claude Code adapter is `internal/harness/claudecode`; `lucy runner --harness claude-code` runs it.

- **Adapter.** An `Adapter` gives a session's arguments and environment, refuses any program but
  its pinned version (an upgrade is held until the contract passes for it), and decodes the
  program's structured output into events tagged with their source (LUCY-RUN-002, LUCY-RUN-003).
- **Session limits.** `claudecode` runs `claude --print` over stream-json both ways, with an empty
  MCP set (`--strict-mcp-config`), no settings file but lucy's own (no user, project or local
  source; nothing pre-allowed; no hooks of its own; skills and slash commands off), no saved
  session, and every permission prompt sent to the adapter. The run directory's CLAUDE.md, or
  AGENTS.md, is appended to the system prompt as framed repository text that grants no
  permission; the directory is empty until slice 6 puts the checkout there.
- **Model and effort.** On a [routed](routing.md) lease the adapter passes `--model` and `--effort`. It
  ends the session if Claude Code starts with another version or model, or its main loop later reports
  another model. Messages Claude Code writes itself (model `<synthetic>`) are not compared.
- **Tool prompts.** File tools on paths inside the run's directory, Bash (`exec`) and
  WebFetch or WebSearch (`fetch`) go to `runner.permit`, decided by the policy engine with the
  Pilot as a worker of the lease's org. Only a ship Pilot proven placed in its org's container is
  allowed `exec` ([policy](policy.md#shell-commands)), on at most 4096 bytes of command; no rule
  allows `fetch`. Exec and fetch text is recorded only redacted, with a digest. Every other prompt is refused.
  A session whose calls keep being refused is ended by the runner's refusal breaker
  ([cancelling a flight and the refusal breaker](cancel.md)).
- **Questions** (LUCY-RUN-013). AskUserQuestion streams as `asking` with the question's id on
  every repeat. The broker records `run.answered` (id and digest) and resends the text in each
  heartbeat reply until the runner acknowledges the id; an asking event for an answered id is
  activity, and an answer a restart lost was never acknowledged, so the runner asks again.
- **Turns** (LUCY-VAL-002). A failed result ends the session: the adapter closes its input. After a
  successful result the input stays open: the runner runs lucy check, then either closes it, ending
  the session, or continues the same warm session with the checks' failures as a new user turn
  (`Conn.Continue`), at most two times. This multi-turn use of stream-json input is tested against
  protocol transcripts only, like the hooks below.
- **Hooks.** The adapter registers lucy, the session's host, for a callback on every lifecycle hook
  over stream-json; each callback is recorded as a `hook` run event naming it and is never acted
  on. No settings file loads, so these callbacks are the session's only hooks. The hook events
  are tested against protocol transcripts only, and are unverified against a real Claude Code
  2.1.332 session until real captures land (D3c).
- **Contract.** The recorded transcripts under `testdata/<pinned version>` are replayed in CI by
  `harnesstest`, which plays the harness's side and follows its documented settings rules;
  `harness-check.yml` checks the newest release nightly and reports it ready or held. Transcripts
  captured from real sessions wait on a real model login (D3c).

## A later run's prompt

The first message of a run's session is its goal. For a later run of a flight (`f#2` and on) whose
checkout holds an earlier run's work, or that was given the owner's answers, the runner adds a
note from lucy after the goal: the earlier work is in the checkout (with its last commit), how
the earlier run ended, and the owner's answers in the owner's words ([a retry continues the
work](retry.md)). `LUCY_RUN_GOAL` stays the goal alone.

## Account state, before every spawn

An adapter that is a `harness.Converger` re-asserts its harness's account state before each spawn
(LUCY-RUN-008), in the org's synthetic home only, through an `os.Root` on that home, so nothing
it writes lands outside it, and the owner's real home is never read. For Claude Code that is
`.claude.json` (onboarding complete, auto-updates off, no user-scope MCP servers; the run's
directory trusted and onboarded with no tools pre-allowed and no MCP servers) and
`.claude/settings.json` (no hooks, hooks disabled); every other key, the login above all, is
kept. A state file, settings file or settings directory that is a symlink, or a state or settings
file that is not a JSON object, is refused rather than overwritten, and so is the spawn. On state that already holds nothing changes; what changed is logged and recorded as
the run's first event.

A `harness.Prerequisite` adapter tells, before a spawn, that its harness cannot run on its own:
Claude Code's needs a login in the org's home, and checks only that `.claude/.credentials.json` is
there or `.claude.json` names an `oauthAccount`, never what they hold. The runner then does not
spawn: it finishes the run `needs_owner` with the need (`harness_login`), and the Tower holds the
flight with a question to the owner (LUCY-RUN-008).

A `harness.SkillHost` adapter names the directory its harness reads skills from (Claude Code's
`.claude/skills`). Before every spawn the runner installs lucy's bundled skills there
(`internal/skills`, LUCY-RUN-009), verifies each against its SHA-256 in the bundled manifest,
and removes everything else through the path guard; a mismatch refuses the spawn. Sessions still
run with skills off (`--disable-slash-commands`) until a live check shows that no skill's
`allowed-tools` skips the permission prompt and that no repository skill loads. The Pilot role's
instructions, the body of its bundled skill, reach the session in lucy's appended system prompt
instead (`harness.Session.Role`), before the repository's instructions.

Token use and cost (LUCY-RUN-011): the adapter reports tokens as `usage` events and the session's
reported cost on its exit; the runner streams the first with the run's events, summed on the run, and
sends the second, in millionths of a US dollar, with the run's finish. Claude Code's adapter counts
each message once: every line of a message adds only what its usage has grown by. At the end of a
turn it adds what the result line's totals hold beyond the main loop's messages, since a message's
lines can stop short of its final output count. Those totals leave out subagents, whose messages
are counted from their own lines alone. A total below the messages' count lowers nothing, because a
run's usage is only added to; the run's events note both figures.
