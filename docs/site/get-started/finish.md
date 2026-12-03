---
id: site-finish
title: Check the record and clean up
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Check the record and clean up

!!! warning "macOS: not yet verified"

    Run on Linux x86_64 only.

## Tokens and cost

In **D**:

```sh
lucy flights
lucy events --run 'demo/greeting#2' | grep -i token
lucy events --run 'demo/add-greeting#1' | grep -i token
```

`lucy flights` sums each Flight's tokens and the cost its harness reported. In 0.16.1 the `tokens`
column leaves out part of the output tokens; input, cache and cost match what Claude Code reports.

## The signed proof of the push

```sh
lucy proof show 'demo/add-greeting#1' | cut -c1-200
```

**You see:** `kind: push`, the commit, the key id, `verified: true` and the signed bundle (cut
here). The statement inside it lists the three checks, all twelve push gates as passed, and the
review's model as `stand-in-no-model`, so the fake review is on the record.

## The audit log

Keep the gateway in B running (and the stand-in in E, if you started it): the gateway signs the
export.

```sh
lucy audit verify
lucy audit export --org demo --to "$DEMO/audit"
F="$(ls "$DEMO"/audit/*.jsonl | tail -1)"
KEY="$(lucy proof key ls demo | awk -F, 'NR==2{print $2}')"
lucy audit verify --file "$F" --bundle "$F.sigstore.json" --key "$KEY"
```

**You see:** `audit: verified`; the file, bundle, entries and head; then `audit: verified` and
`signature: verified`, `org: demo`. Here the key comes from the same lucy that signed. For real
evidence, take it from a lucy you trust, never from beside the export.

Show that tampering is caught:

```sh
F="$(ls "$DEMO"/audit/*.jsonl | tail -1)"
sed 's/"daemon"/"owner"/' "$F" > "$DEMO/audit/tampered.copy"
lucy audit verify --file "$DEMO/audit/tampered.copy"
```

**You see:** `audit: broken` and `the entry was changed`.

## Clean up

`Ctrl-C` in C, E, B and A (`lucy daemon stop` in D also stops the daemon). Then, in a normal shell:

```sh
rm -rf "$HOME/lucy-demo" /tmp/lucy-verify
```

This removes the walkthrough's data, vault, tools and, on Linux, its Claude login. On macOS (not
verified), check Keychain Access for a Claude Code entry made by the login step.

## If something goes wrong

| Symptom | Fix |
|---|---|
| `lucy daemon is not running` | That terminal did not `source ~/lucy-demo/env.sh`, or A stopped |
| `lucy --version` shows another version, or is not found | The same: source `env.sh` again |
| A run fails with a version error | Run `lucy preflight --yes` again; the runner needs Claude Code 2.1.332 exactly |
| The login decision comes back after `done` | The login did not land in the walkthrough's home: log in again, then answer again |
| `lucy flights report` says there is no report | Wait a minute and retry |
| The Pilot answered without asking | Models vary. The login decision still shows the decision flow |
| B shows `routes=1` for the coding Flight | The daemon was not restarted after the reload: restart A, then B |
| The coding Flight ends `push_held` | Read `lucy events --run 'demo/add-greeting#1'`: it names the gate. For `review-passed` or `proof-signable`, check that B and E are both running |
| The coding Flight ends without a commit | The Pilot worded a git command differently; lucy accepts only the two literal forms |

## What this did not show

- No real repository, pull request or merge: see the [status](../index.md#status).
- No real review. A real one needs a model API key in the vault and a gateway route to it.
- No isolation: a Pilot on your host runs as your user. Only run Flights you wrote.
- A Claude Code Pilot has no shell. On a fixture the runner performs just `git add -- <one file>` and
  `git commit -m '<message>'`; every other command is denied.
- A research Pilot cannot fetch from the web: no policy rule allows it.
