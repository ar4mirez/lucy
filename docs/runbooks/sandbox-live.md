---
id: runbook-sandbox-live
title: Exercise the container operations on a real berth
status: active
version: 4
owner: ar4mirez
requirements: [LUCY-SBX-001, LUCY-SBX-003]
---

# Exercise the container operations on a real berth

Use this runbook to run `TestSandboxLifecycleLive`, which drives lucy's daemon through its API to
start, restart and stop a throwaway org's container on a real berth, and checks the idle stop's
rules against it. Every other test of these operations uses the fake berth. CI's `pilot-isolation`
job runs it on every pull request; nothing else does unless you set the variable below.

## What it touches

Only what it makes: a berth home in a new scratch directory (never `~/.berth` or any berth home you
use), its own `berth serve` on a socket there, an org with a random name (`live-` and random
characters) and the Docker container berth names for it (`claude-<org>`). It stops if a container
of that name already exists, and removes the container when it ends. It sets `HOME` and the XDG
directories to empty scratch ones. It never opens your berth's socket and never asks about any other
org. Do not point it at one: its configuration has no such option, and you should not add one.

## Needs

- Linux, an unprivileged user, and Docker that user can use, with network access to pull berth's
  org image. Run it on a machine where a short-lived extra container is fine.
- The `berth` binary under test in a directory by itself. CI uses v0.16.0:

```sh
mkdir -p bin/.sandbox-live
curl --fail --location --output bin/.sandbox-live/berth.tar.gz \
  https://github.com/ar4mirez/berth/releases/download/v0.16.0/berth_0.16.0_linux_amd64.tar.gz
echo "04e353744efd1afcd92f9c26177246d67eceb5fb2fbce08c8990c7674b017fee  bin/.sandbox-live/berth.tar.gz" | sha256sum --check --strict
tar -xzf bin/.sandbox-live/berth.tar.gz -C bin/.sandbox-live berth
```

## Steps

```sh
LUCY_SANDBOX_LIFECYCLE_DIR="$PWD/bin/.sandbox-live" \
  go test -timeout=10m -count=1 -run '^TestSandboxLifecycleLive$' -v ./cmd/lucy
```

It takes a few minutes, mostly the first image pull. Without the variable the test is skipped.

## What passes

1. `up` through the daemon starts the container: berth reports it running with a start time, and
   Docker lists it. `restart` gives a later start time. `down` leaves neither. The provider
   `lucy runner` opens from the same binding, with no socket named, reports the same start time.
   While it runs, berth's inspect answers and `lucy preflight --check` fails on the container's
   credential mounts.
2. After an `up` and ten seconds with no work, the daemon's timer stops the container by itself.
3. After an `up` and a restart made directly on berth's API, outside lucy, the container is still
   running well past the idle time: the start berth reports is later than lucy's own.

## If it fails

Read the test's output: it prints the throwaway berth's log on failure. A leftover container is
named `claude-live-...`; if the test was killed, remove it with `docker rm -f` by that name and
delete the scratch directory under the temporary directory (`ls-...`). Never remove a container you
did not see this test create. A failure of step 3 on a berth other than v0.16.0 may mean its
`started_at` changed (the sheet must report it to the second at least): check berth's release notes
before changing lucy's rule.
