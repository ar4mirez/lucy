---
id: tech-sandbox
title: The org sandbox and the runtime seam
status: active
version: 26
owner: ar4mirez
requirements: [LUCY-SBX-001, LUCY-SBX-002, LUCY-SBX-003, LUCY-SPEC-016]
---

# The org sandbox and the runtime seam

How lucy runs an org's container (TECH.md section 6). The seam is `internal/sandbox`; berth, the
first provider, is `internal/sandbox/berth` ([D3a](../decisions/D3a-berth-sandbox.md)).

- **Provider.** A `sandbox.Provider` runs org containers: it reads an org's container (`Status`)
  and runs an operation on it (`Do`: `up`, `restart` or `down`), without deciding anything itself.
  It is the ai-sdlc `Sandbox` interface (LUCY-SPEC-016): an `AdapterBinding` resource with
  `interface: Sandbox` names the provider's `type`, the major `version` of its contract and its
  `config`, and `sandbox.Providers` opens it. A new runtime, a cloud runner say, is a new provider
  type registered there; nothing in the core changes (LUCY-SBX-002). A binding's config never holds
  a credential.
- **The guard.** Nothing calls a provider's `Do` but `sandbox.Sandbox`, because each operation
  stops the work running in the container. It lists the sessions live in the org's container (the
  runner broker's leased runs placed there, `runner.Broker.LiveInContainer`; a lease that has run
  out but is not yet recorded as expired still counts) and asks the policy engine with the
  `container` action kind and those sessions as facts. The decision is recorded on the `policy`
  stream and a `sandbox.requested` event on `sandbox/<org>` before the provider is called, and
  what the provider did is recorded as `sandbox.acted`. With no live session the operation is
  cleared; with live sessions it is holding, and `Confirm` records the owner's confirmation
  (`sandbox.confirmed`, actor `owner`): an approval bound to that operation on that container and
  to exactly the sessions the owner was shown, so a session that starts or ends since makes it
  lapse, and a cleared request retires every earlier confirmation of that operation, used or not.
  Only the daemon and the owner may ask; an agent's request is denied (LUCY-SBX-003). One operation
  runs at a time.
- **The hold.** A cleared `restart` or `down` first holds the container in the runner broker
  (`runner.Broker.HoldContainer`): one store transaction checks that the container's live sessions
  are still exactly those decided on and records `container.held` on `container/<org>`. If they
  changed, nothing is recorded or done and the requester asks again. While held, the broker leases
  no run of that org to a runner placed in a container: such a runner is given the oldest queued run
  of an org that is not held, and when every queued run's org is held it is refused with a typed
  "sandbox busy" refusal (`runner.ErrSandboxBusy`, the API's `sandbox_busy` error, -32007, on
  `runner.lease`), which the runner takes as lease again later. That refusal is the backstop for a
  hold set between a runner's poll and its lease: `runner.queued`, asked with the runner's
  placement, counts a runner placed in a container none of a held org's runs, so an idle one never
  leases and adds nothing to the log while the hold lasts. Host runners are not held. The Sandbox records `container.released` once the
  provider is done, whether it succeeded or failed. The hold is a projection of the log, so a
  daemon restart rebuilds it, and it expires after `sandbox.HoldTTL` (15 minutes, which also bounds
  the provider's operation), so a daemon that dies mid-operation cannot leave it stuck. `up` needs
  no hold: no runner is inside a stopped container. `sandbox.acted` and the release are recorded
  even when the request's context ended, since the provider may already have acted.
- **berth.** The provider talks to berth only through berth's documented HTTP API v1, on its Unix
  socket (no token: only its owner can open it) or over TLS with a bearer token. It reads
  `GET /v1` (`berth.api/v1`) and an org's sheet `GET /v1/orgs/{org}` (`berth.info/v1`: `running` or
  `stopped`), and runs `POST /v1/orgs/{org}/{up,restart,down}` with berth's own confirmation,
  `confirm` set to the org's name, which it sends only when the guard has cleared the operation.
  Failures are `berth.error/v1` documents, mapped onto the sandbox's errors (404 not found, 401 and
  403 refused, 409 not in a state for this, 5xx unavailable). An answer of another schema version, an unknown state,
  an answer for another org, an error without its document or a body over 1 MiB is refused as a
  contract break, never guessed at. Its binding takes `socket` only, for now.
- **The contract.** `internal/sandbox/berth/testdata/berth-api-v1.json` is an unchanged excerpt of
  berth's OpenAPI document with the operations lucy uses: the org's state and its up, restart and
  down; and, for slice 18 ([D16](../decisions/D16-pilots-in-berth-containers.md)), its supervised
  processes, socket mounts, tool pins and placement keys; its managed checkouts and registered
  repositories; and its [held egress narrowings](egress.md#the-berth-dependency). The excerpt comes
  from berth v0.17.0, except the egress operations, which come from a later commit it names. The
  tests check every request the client sends against its request schemas, and every answer of the
  fake berth server (`berthtest`, which also applies berth's documented rules: unknown arguments, a
  missing `confirm`, a read-only server) against its response schemas. Unit tests use only the fake;
  CI's `pilot-isolation` job runs a real berth 0.17.0.

- **Managed checkouts.** A provider whose containers allow an orchestrator's checkouts only when
  registered is a `sandbox.Checkouts`: it says its version, lists an org's registrations and
  repositories, and adds or replaces one registration (berth 0.17.0). The container runner and
  `lucy preflight` use it ([sandbox-pilots](sandbox-pilots.md)). The write restarts nothing, so it
  takes no `sandbox` clearance.

- **Inspection.** A provider that can say what an org's container holds without changing it is a
  `sandbox.Inspector`: each variable by name with the kind of its value, every mount with its flags,
  and the socket mounts (berth 0.15.0's `berth.inspect/v1`). Values never leave berth.
  [`lucy preflight --check`](preflight.md#containers) is its one caller.
- **Supervised processes and placement** (slice 18, [D16](../decisions/D16-pilots-in-berth-containers.md)).
  A provider that offers them is a `sandbox.Processes`: it starts, reads and stops a named process in
  an org's running container (berth's never restarts a Pilot's), lists the org's socket mounts and
  pinned tools, and lists the keys that verify its placement tokens. `sandbox.VerifyPlacement` checks
  a token as berth's decision 216 defines it: a compact JWS, alg EdDSA, typ `berth-placement+jwt`,
  signed by a listed key not past its `not_after`, issued by berth, good for at most 15 minutes and
  not expired. `sandbox.CheckPlacement` then places it: the org and process named, and the
  container's `started_at` the org's sheet reports now, so a token from a recreated container does
  not count. The fake berth signs its tokens with a fixed test key.

- **The container Pilot** (slice 18). The I/O shim, the runner's container path and checkout, the
  git and gateway sockets, placement proven by the daemon, one live run per org container and a
  contained run's checks are in [sandbox-pilots](sandbox-pilots.md).

- **The owner's requests and confirmation.** `sandbox.request` (scope `admin`, a recorded command)
  is the owner's `lucy sandbox up|restart|down <org>`: the daemon asks the guard as the owner
  (`policy.RoleOwner`), and answers the decision, the sessions and whether the provider acted. The
  `sandbox_held` projection keeps, per org and operation, the latest request that waits on the
  owner: the decision, its outcome (holding, or denied when an earlier confirmation lapsed) and
  the sessions it would stop. `sandbox.held` (scope `read`) lists them and `sandbox.confirm`
  (scope `decide`, a recorded command) confirms one by its decision: a decision a newer request has
  replaced is refused, so the owner confirms only sessions they were shown. `lucy sandbox held` and
  `lucy sandbox confirm <org> <op> <decision>` are the CLI. A confirmation does not touch the
  container; the next request is cleared on it.

- **The daemon's containers** (`internal/daemon`, LUCY-SBX-001). For each org with one Sandbox
  binding that opens, the daemon keeps one `sandbox.Sandbox` in front of the binding's provider,
  made once so an org's operations stay serialized across config reloads. Its provider is the org's
  binding as the daemon reads it now, so a reload that drops the binding refuses the org's next
  request as `unavailable` before anything is decided or recorded, and the daemon never acts on an
  org it holds no binding for. `sandbox.held` lists the log's held operations whether or not their
  org's binding is open. Held operations, confirmations, holds and which containers lucy started
  are all the log's, so a restarted daemon keeps them. Setting `Options.Containers` is what lets
  `sandbox.request`, `sandbox.held` and `sandbox.confirm` serve real state.

- **Idle orgs.** `Sandbox.StopIdle` stops an org's container that is running and has had no
  work for the idle time (30 minutes by default): no run of the org is queued or live in its
  container (`runner.Broker.OrgActivity`; a session on this machine does not count), and the
  latest moment one of its runs did something or ended is that long ago. The daemon runs it for
  every org with a Sandbox binding on a timer (every minute; `Options.IdleEvery` and `IdleAfter`
  set them for tests). The stop is the ordinary guarded `down`, decided as the daemon's, so a
  session that started since the check holds it for the owner, and the container is held while it
  stops. Only a container lucy started is stopped: of lucy's operations on it (on `sandbox/<org>`)
  whose `sandbox.acted` has no error, the latest `up` or `down` must be an `up`, and the provider
  must report a start (`Status.StartedAt`, berth's `started_at`) no later than when lucy recorded
  its latest successful `up` or `restart` as done, so a restart made outside lucy since shows. The
  idle time counts from the latest of that `up` or `restart` and the org's last work. Otherwise the
  container may hold work lucy does not know of, and it is left alone and reported as
  `not_started_by_lucy`: lucy's latest successful one is a `down` or there is none, someone
  restarted it since, or the provider reports no start time. The comparison is to the second, as
  berth reports it, on one clock: a restart outside lucy in the second lucy's own ended in is not
  seen. A failed operation changes nothing, so a failed idle stop is tried again on the next check.
  A stopped container and a busy one are left alone too, and nothing is recorded for any of these.
  `StopIdleOrgs` checks only the orgs it is given, never another.

## Checked against a real berth

The provider's `up`, `restart` and `down` and the idle stop are checked against a real berth 0.17.0
by CI's `pilot-isolation` job, in a throwaway org ([sandbox-live](../runbooks/sandbox-live.md)).

berth v0.14.0 provides the Sandbox operations lucy's container Pilots use
([D16](../decisions/D16-pilots-in-berth-containers.md)). berth's `GET /v1` document's schema name, `berth.api/v1`, is
served but not written in berth's docs.
