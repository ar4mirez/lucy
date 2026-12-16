---
id: site-cli-runtime
title: Container runtime helpers
status: active
version: 5
owner: ar4mirez
requirements: []
generated: true
---

# Container runtime helpers

Usage captured from lucy {{ lucy_release }}. See the [release limits](../../limitations.md) before
using these commands.

## lucy pilot-io

```text
Usage:
  lucy pilot-io --socket <path> [--checkout-root <work> --checkout-dir <dir>] [--run-env] --
    <program> [args...]

Runs inside an org's berth container as a run's Pilot process: the runner on the host starts
it through berth, never by hand. It dials the run's I/O socket, mounted into the container, sends
its berth placement token (the file BERTH_PLACEMENT_FILE names) and waits. Only once the runner
verified where it runs does it start the program, and it relays the program's stdin, stdout and
stderr, its exit code and a stop, over that socket. A refused placement starts nothing and exits
126. The program gets the shim's environment without BERTH_PLACEMENT_FILE, and the run's
LUCY_RUN_* variables, which the runner sends over the socket once it verified the placement: berth
is never given them, so its credential check does not read a flight's name or goal. --run-env says
the runner does so; a lucy without the flag refuses it rather than drop them.
For a Pilot with a checkout, the shim reserves the directory named for the run and generation
under --checkout-root after placement, first removing those earlier runs' Pilots left there. It
removes the directory after the program exits, and reports a refusal without changing the exit.
```

## lucy pilot-checkout

```text
Usage:
  lucy pilot-checkout --git <socket> --dir <dir> [--prepared] -- <program> [args...]
  lucy pilot-checkout --relay

Runs inside an org's berth container, as the program lucy pilot-io starts once the runner verified
the Pilot process's placement: the runner names it, never by hand. It clones the run's base
from the run's git socket, mounted into the container, into dir, which must not exist yet. The
shim may instead reserve an empty dir and pass --prepared. The checkout's remote is the socket,
through lucy git-relay, so the Pilot fetches the base and pushes
its branch there and nowhere else. Then it becomes the program, working in the checkout.

--relay only prints the path of this lucy, the relay such a checkout's remote names. The runner
asks it of a run's placement probe and registers it with berth.
```

## lucy git-relay

```text
Usage:
  lucy git-relay <socket> <service>

git's ext:: transport command for a run's Pilot in its org's container: the run's checkout
names its remote as
  ext::lucy git-relay /run/berth-mounts/lucy/<process>.git %S
with protocol.ext.allow=always, and git runs this to fetch or push. It dials the run's git socket,
mounted into the container, asks for the service (git-upload-pack or git-receive-pack, nothing
else) and relays git's stdin and stdout. The runner on the host serves the run's base only, and a
push lands in the run's quarantine, never in the real repository: it becomes the run's branch only
when lucy's push gate clears it.
```

## lucy check-stages

```text
Usage:
  lucy check-stages --root <dir> --fresh

Runs inside an org's berth container, as the program lucy pilot-checkout starts in a fresh
checkout of the commit to check: the runner names it, never by hand. The checkout is named
src, in the check's own directory, which must be a real directory, not a symlink, holding only the
checkout; otherwise nothing runs. There it makes the check's own home, temporary and cache
directories, each new and empty, beside the checkout. It reads a run's check stages as JSON on
stdin, runs each in the checkout with only PATH, USER, LOGNAME, the locale, TERM and TZ from its
environment, and HOME, TMPDIR, the XDG base directories and the Go, npm and pip caches pointing
into those fresh directories, never the container's own. It writes their results as JSON on
stdout. The runner on the host hashes its own work tree, keys and keeps the results.

Then it removes the check's directory, its checkout and fresh directories with it. --root is the
container's working directory: the check's directory goes only if it is a real directory strictly
inside it, named as the runner names a check's, and holds neither / nor the home directory.
Otherwise it stays and why is on stderr; either way the results and the exit status are the
stages'.

--fresh is required: a lucy too old to give a check fresh directories refuses it, so the runner
never takes results from a check that ran in the container's own.
```

## lucy git-limit

This internal helper returns usage as an error when passed `--help`.

```text
error: gitsock: git-limit takes <bytes> -- git <args...>
```
