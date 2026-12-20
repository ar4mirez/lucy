---
id: tech-worktree
title: The worktree pool
status: active
version: 12
owner: ar4mirez
requirements: [LUCY-RUN-007, LUCY-SPEC-017]
---

# The worktree pool

Where a run's checkout of its repository comes from (TECH.md section 6). The code is
`internal/worktree`. The rule it keeps: unlanded work is never torn down.

- **Layout.** Under the pool's root (0700), per org and repository: `base.git`, a bare clone of the
  repository's remote, fetched into `refs/remotes/origin` before every fresh preparation and
  release; and `slot-<n>`, slot n, a `git worktree` of it. A pool holds at most `Max` slots per
  repository (4 by default) that are leased or broken; a quarantined or discarded slot is not
  counted. A lease when that many are leased or broken and none is free is refused (`ErrBusy`). An
  existing clone of a different remote is refused.
- **States.** A slot is `free`, `leased` (with its preparation `preparing`, `ready` or `failed`),
  `quarantined` (its run finished with work that has not landed), `broken` or `discarded`. Its life
  is recorded on the repository's `worktree/<org>/<repo>` stream: `worktree.added`,
  `worktree.leased` (the run, its branch and base), `worktree.prepared` (the commit it was reset
  to), `worktree.prepare_failed` (why), `worktree.released` (the head it held and which proof
  applied), `worktree.quarantined` (the head and why), `worktree.broken` and `worktree.discarded`
  (by whom, the run, its branch and head). The `worktree_slots` projection is the pool's whole
  state, so a restart knows every slot and who holds it.
- **Reserve, in the lease.** `runner.lease` reserves the run's slot in one store transaction and
  runs no git: the slot the run holds already, else a free slot, else a new one (numbers only
  grow; a discarded number is never used again). The base must be a branch name by git's rules,
  checked without git. The lease returns the slot's path and branch with `worktree_state:
  preparing`.
- **Prepare, in the background.** The daemon then prepares the slot under its own context, bounded
  by `WorktreePrepareTimeout` (30 minutes by default) and cancelled only when the daemon stops,
  never by the API call's deadline. A fresh lease makes the clone if needed, runs `git worktree
  prune` and a fetch, resolves the base, frees each quarantined slot whose work has landed since,
  and resets the slot to the base with everything else in it removed (`checkout --force`, `reset
  --hard`, `clean -ffdx`), or makes its worktree when it has none, on a fresh branch
  `lucy/<run>-<hash>` (the run id with anything but letters, digits, `.`, `_` and `-` made `-`, then
  the first 8 hex digits of the SHA-256 of the run id, so two runs never share a branch). Ready is
  recorded with the base commit. Only a slot whose work landed, or never started, is free, so the
  reset loses nothing.
- **The tip a GitHub push expects.** The daemon reads the exact run branch under
  `refs/remotes/origin/` in the pool clone. An absent ref means the clearance only permits
  creating the branch. For an existing ref the new commit must descend from the last fetched
  tip. Git's upstream checks that the old object ID still matches before updating the ref.
  See [the push gate](check.md#push).
- **A validation run's slot.** A lease that names a pull request's head (`Source.Acquire`'s head
  and pr, a validation run: [merge](merge.md#holder-flights)) is prepared the same way, except that
  the daemon fetches the remote's `refs/pull/<n>/head` into `base.git` at `refs/lucy/validate/<n>`
  and refuses the preparation (nothing is checked out) unless it names exactly that head. The slot
  is checked out at the head, on the run's branch, which is never pushed, and its base commit is
  the head's merge-base with the base as fetched, so a diff from the base holds every change the
  pull request makes.
- **A refresh run's slot.** A [refresh run](refresh.md) (`Pool.ReserveRefresh`) verifies the pull
  request's head the same way and checks the slot out there, but its base commit is the base's tip,
  which `refs/lucy/base/<branch>` names for the run to merge. An earlier refresh run's unpushed
  commits that descend from that head are carried on from.
- **A retry's slot (resume).** A fresh lease of a run that follows earlier runs of its flight
  (`f#2` follows `f#1`: the pool is given them newest first, at most 50) does not start at the
  base when one of them left work. The daemon takes the newest earlier run whose own branch
  (`branchFor`, still in `base.git` because a run that ends with unlanded work is quarantined)
  has commits that are not on `refs/remotes/origin/<base>`, and ignores a tip that has landed or
  has no history in common with the base. The slot's new branch starts at that tip, the run's base
  commit is the tip's merge-base with the base (so a diff from the base holds all the flight's work
  so far), and `base.git` gets the marker `refs/lucy/resume/<new branch>` at the tip, which a
  runner reads to know the checkout holds earlier work. `worktree.prepared` records `resumed` and
  `resumed_from`. A lease with no such work, a validation lease and a lease of a first run start at
  the base as before. The earlier run's branch is never changed, and nothing is pushed: the work
  reaches the remote only through the push gate, as any run's does.
- **How a preparation fails.** A failure of the slot's own worktree (a `git worktree add` or reset
  that fails, a path that is not a directory) is recorded as broken, with git's error: the slot is
  never leased again. A failure that is not the slot's own (the fetch, a base the remote lacks, a
  clone of another remote, the run's branch holding commits that have not landed) is recorded as
  `prepare_failed` with the error; a cancellation or a timeout is recorded the same way with the
  fixed reason that the preparation stopped, and never as broken. Either leaves the slot reusable: a
  fresh lease, which never held the run's work, is given back free, and the next preparation of it
  repairs or resets it. The run sees `failed` with the reason.
- **The runner waits.** `runner.slot`, a read-only query (it neither renews the lease nor rotates
  the token, and records no command, event or audit entry; refused as `fenced` unless the runner
  holds the run under that fence), reports the run's `worktree_state` (and `worktree_error` when
  failed); `runner.heartbeat` reports the same. A runner holds a preparing lease without starting
  the work, polling `runner.slot` from 250 ms, doubling to 5 s, and heartbeating only on the
  lease's usual schedule (a third of its life), so waiting adds no renewals or token rotations. It
  starts the work at the first poll or heartbeat that reports `ready`, so a slot prepared in
  moments starts its run within about a second; it finishes the run as failed with the reason when
  one reports `failed` (or none), or when the preparation is still not done a minute past the
  lease's `worktree_deadline` (when the daemon stops preparing it at the latest), and as stopped
  when the Tower stops it first. A lease with no worktree starts at once.
- **The lease fails at once** when the pool's root is not a directory only its owner can open, or
  the org or repository is not a valid name: those are checked when the slot is reserved, and the
  lease carries `worktree_error`. A preparation records how it ended on every path, a failed read
  of the slot or a failed record of ready included.
- **Restarts.** When the daemon starts, before it leases anything, a slot still recorded as
  preparing (the daemon stopped without recording how its preparation ended) is recorded as
  stopped: its run sees `failed`, and a retry, a new generation, gets a fresh preparation. The slot
  of each run that has finished is released, as a release cut short by the stop would have been.
  A daemon that stops cleanly waits for its preparations and releases to record how they ended.
- **A run that holds a slot already.** Reserving again (a retry, or a restart after the lease was
  recorded) returns the same slot, prepared again. Its worktree is made again when it is missing or
  not a worktree of `base.git`, put on the run's branch (`checkout -B` at the base, which keeps
  untracked and ignored files) when it is clean at the lease's base commit, and otherwise left as
  it is, since it may hold the run's work. When the run's branch has commits beyond the base, the
  worktree is made on that branch, or a clean one checked out on it, and the branch is never moved.
- **Release, when the run finishes.** In the background too. A slot never made ready for the run
  is given back as it is (`unprepared`): the run's work never started in it. Otherwise its work has
  landed when the worktree has no uncommitted change (tracked or untracked; ignored files do not
  count) and its head is:
  - `empty`: the base commit the slot was leased at, so there is nothing to keep;
  - `ancestor`: on the base branch as fetched now (a merge or a fast-forward);
  - `merged`: exactly the head of a pull request the forge reported merging, whose merge commit
    (or squashed commit) is on the base branch (squash merges leave the slot's own commits off the
    base); or
  - `pushed`: a commit every one of whose ancestors is on a ref of the remote (`refs/remotes/origin/*`
    after a fetch), so a run that pushed its branch frees its slot.
  - `validated`: a validation run's slot still at the head it was checked out at, since lucy made
    nothing in it.

  The proof that applied is recorded with the release.
- **Quarantine.** A slot whose work has not landed is quarantined, recorded with why: `uncommitted
  changes`, `commits on no remote ref`, or `its work could not be checked` (the fetch or a read of
  the worktree failed). Its work is kept untouched; it is never leased again and not counted
  against `Max`, so the pool grows a new slot and no repository deadlocks. A later release of it,
  or the next fresh preparation of the repository, frees it once its work has landed (its branch
  pushed, say). A release whose context ends records nothing and leaves the slot as it was.
- **Handback.** The daemon keeps unlanded work and any prepared slot a stopped Pilot could
  still be writing to. `worktree.handback_quarantined` records the slot, its run, head and
  handback. These slots stay quarantined until the owner discards them.
- **`lucy worktree ls [--org <org>]`** (`worktree.list`, read scope) shows each slot: its
  `<org>/<repo>/<number>`, state, preparation, run, branch, head, and why it is held when
  quarantined or broken.
- **`lucy worktree discard <org>/<repo>/<slot> --confirm <org>/<repo>/<slot>`**
  (`worktree.discard`, admin scope: the owner only) is refused unless the confirmation repeats the
  slot exactly and the slot is quarantined or broken, never free or leased. It records
  `worktree.discarded` before it removes anything, then removes the slot's directory through the
  path guard's `RemoveAll`, with the pool's root as the one root, and runs `git worktree prune` in
  `base.git`. The run's branch stays in `base.git`, so its commits are recoverable until `git gc`;
  work never committed is gone. A discard whose removal failed can be repeated.
- **Concurrency.** A Pool runs one preparation, release or discard of a repository at a time, so
  git steps on `base.git` never race; a reservation is one store transaction, so two runs never
  share a slot. One Pool per store is the unit of concurrency.
- **A clone left without origin.** If making `base.git` stopped after `git init` and before the
  remote was added, the next preparation adds it, as long as the clone holds no refs; otherwise it
  is refused.
- **git.** The pool runs git with an environment of its own: no system or user configuration
  (`GIT_CONFIG_NOSYSTEM`, `GIT_CONFIG_GLOBAL=/dev/null`), the pool's root as HOME, no credential
  prompt, a C locale, and only the `https`, `ssh` and `file` transports (`GIT_ALLOW_PROTOCOL`), so
  a remote can never name a transport that runs a command. Org and repository names are labels, a
  remote may not start with `-` or name a `::` transport, a release's proof must name full object
  ids (40 or 64 hex digits) and is passed after `--end-of-options`, and every path is passed after
  `--`. Besides a discarded slot, what the pool lets git remove is `base.git`'s stale worktree
  registrations (`git worktree prune`) and, when a free slot is reset for a new lease, that slot's
  tracked changes and its untracked and ignored files. A held or quarantined slot is never reset.

- **Placing runs.** A run placed on the host, of a project whose Runway (`lucy/v1alpha1` `Runway`,
  in the org's namespace) names a `repository` (`owner/name`), works in a slot of it
  (`worktree.Source`), at the run's base (the Runway's `defaultBranch`, `main` by default). The slot
  is the program's working directory, where its prompted file tools are allowed and where its
  harness reads the repository's instructions, while its TMPDIR stays the run's scratch directory
  and its HOME the org's. A slot that cannot be reserved is reported (`worktree_state: failed`,
  `worktree_error`), and the runner fails the run without starting it; a project whose Runway names
  no repository gets no checkout. For a run placed in its org's container, the slot stays on the
  host and the Pilot works in a disposable checkout served from that slot. The remote is
  `https://github.com/<owner>/<name>.git`; the daemon's git has no credentials of its own, so a
  private repository cannot be fetched yet.

## An org's WorktreePool

An org declares its pool with the spec's `WorktreePool` resource (`ai-sdlc.io/v1alpha1`, in its
namespace, at most one), LUCY-SPEC-017. lucy accepts only what it acts on: `layout` as
`workspace-scoped` (every slot lives under lucy's data directory, apart from the clone) and
`cleanup.onMerge` as `true` (a slot is given back once its work has landed). The members the
loader fills with their schema default (`staleThresholdDays` 14, `basePort` 3190,
`ownershipGuard` strict, `cleanup.onAbort` and `cleanup.onTimeout` true) are accepted only at that
default, the same as leaving them out. `rootDir` and every other field are refused by name, as not
supported yet: the pool's root stays under lucy's guarded data directory. An org whose WorktreePool
the schema or lucy refuses, or that declares two, has its Flights held with the `Dispatched`
reason `WorktreePoolInvalid`; lucy's defaults never stand in for a pool it cannot accept.

A container-placed run gets a slot too. The slot stays on the host and is never mounted: its base
reaches the org's container through the run's git socket ([sandbox](sandbox.md),
[D16](../decisions/D16-pilots-in-berth-containers.md)). The runner takes the Pilot's pushed commit
into the host slot at the end of a successful turn, before closing the harness session. The shim
removes the container checkout after the harness exits. The slot keeps its regular release and
quarantine rules.

## Not built yet

- TODO(LUCY-RUN-007): the Tower giving a slot back at takeoff with its merge as the proof (the hosted
  Tower's forge merges nothing yet: [merge](merge.md)), and fetching a private repository (its credentials through the
  org's gateway).
