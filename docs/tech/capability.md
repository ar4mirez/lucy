---
id: tech-capability
title: Capability tokens
status: active
version: 17
owner: ar4mirez
requirements: [LUCY-CRED-003, LUCY-RUN-010]
---

# Capability tokens

What a run presents to its org's credential gateway to use a route (TECH.md section 6). The code
is `internal/capability`; the gateway checks tokens through the daemon
([gateway](gateway.md)); the owner lists and revokes them with `lucy capability`.

- **Issue.** When a runner leases a run (`runner.lease`), the daemon issues a token for it and
  returns it in the lease, to that runner only: `lcap_` and 32 random bytes, base64url. It is
  scoped to (org, run, actions, expiry): the run's org, the run and the lease's fencing token, the
  org's ordinary routes (every route not marked `for: daemon` or `for: push`, its
  [model route](gateway.md#the-model-route) among them), and an expiry five minutes after issue. Every run's token, a ship
  run's as a research run's, is read-only, recorded so on `capability.issued` (`read_only`): it
  may read with GET or HEAD and [call its model](gateway.md#the-model-route), and every other
  write is refused, so no forge write is reachable from a run ([egress](egress.md)). A token
  issued before that field existed is not read-only. The daemon keeps
  only its SHA-256: the `capability.issued` event and the `capabilities` projection hold the
  digest, never the token, and the token's id is the digest's first 16 hex digits. If a token
  cannot be issued, the lease is not handed out.
- **Renew.** Each successful `runner.heartbeat` of a live lease returns a fresh token for the same
  run, fence, org, routes and read-only scope, and revokes the ones before it (reason `rotated`) in the same
  transaction; the runner keeps only the newest. A renewed token expires five minutes on, but
  never past four hours from the lease's first token or from the owner's latest answer. Once
  the window ends, the gateway refuses the expired token and the next heartbeat stops an active
  run with the recorded reason `access window of 4h reached`. A run parked on a question keeps
  its lease and can resume when the owner answers ([Reissue](#reissue)). So does a run whose
  answer a daemon restart lost, until it streams other work: its runner asks the question again.
  A token the owner revoked is not renewed, and a heartbeat that says stop
  renews nothing and revokes the run's tokens (`stopped`). Finishing a run revokes them
  (`finished`); a lease that runs out gets no heartbeat, is refused at once, and the daemon's
  lease-expiry timer revokes its tokens (`run ended`).
- <a id="reissue"></a>**Reissue.** A run parked on an owner question keeps its lease with
  heartbeats, and the four hours run from the lease's first token, so a wait longer than that
  ends the window the run's token lived in. The owner's answer is an act of the owner, so it opens
  a new one: the first `runner.heartbeat` that carries an answer (`Issuer.Reissue`) returns a fresh
  token for the same run, fence, org, routes and read-only scope, whose lease start is that
  moment, so it has its own four hours, and renewals go on from it. `MaxTTL` is unchanged and no
  token is ever extended: each lives at most four hours from its own window's start, five minutes
  at a time. The tokens before it are revoked (reason `reissued after the owner's answer`) in the
  same transaction, so two live chains never coexist for one run, and a `capability.reissued`
  event beside the `capability.issued` one names the new token's id, the one it replaced, the
  run, fence and question (never a token). The answer is given on each heartbeat until the runner
  acknowledges it, but one answer opens one window: the later beats renew the token within it,
  as any heartbeat does, and record no second `capability.reissued`. Once that window ends, the
  heartbeat stops the run with the same access-window reason and withholds the answer.
  Reissue also stops the run and withholds the answer if the owner revoked its newest token or
  its lease ended. A run that never had a capability receives its answer as usual. When
  capability renewal or reissue stops a run, the daemon records a `run.stop_requested` with a
  reason the owner can read, and revokes the run's tokens (`stopped`). The runner finishes the
  run as stopped, and the flight's `task.pilot_exited` carries the reason. If the work failed on a
  refused call before the stop reached it, the run ends as failed, still with the access-window
  reason; its `run.finished` event keeps the failure's own text.
- **Check.** Each request to the gateway carries the token in `X-Lucy-Capability`; a request
  without one is refused before any credential is read, and the header is never forwarded. The
  daemon checks the token in `gateway.verify` before the gateway reads the credential or looks the
  upstream up, and again in `gateway.use`, before the policy decision: it must be one it issued
  (compared on the digest in constant time), not revoked, for this org and for this route, before
  its expiry, for a read-only token a GET, HEAD or
  [model call](gateway.md#the-model-route) whatever the route allows, and its run must still be leased under the same fence, before the lease expiry the
  runner itself last earned: a restarted daemon moves the lease to keep the run for its runner,
  but that lends the token nothing until the runner renews the lease. So a token dies with its run, and a token from a replaced or expired lease is refused, even
  before the daemon records the expiry. A refused token is recorded as `gateway.denied` with its
  id and run and the reason (unknown, revoked, expired, out of scope, run ended, read-only); a cleared request
  records the run and capability id with its decision, and the run is an input of the decision.
- **Supervisor capabilities** (LUCY-RUN-010). For each model call
  of an org's supervisor, the daemon issues a token whose principal is `supervisor/<org>` (where a
  run's token records its run, with fence 0), for the org's one model route, expiring two minutes
  on and never more than ten. It is recorded, listed and revoked like any; the gateway verifies it
  the same way, with no lease to check, and the run sweep leaves it to expire. A run token can never
  take that principal. The daemon uses the token in the call and keeps only its digest.
- **Forge capabilities.** The daemon mints `forge/<org>` in-process with `IssueForge`. It has
  fence 0 and is scoped to one org and one `for: daemon` route. It lives for two minutes. The
  daemon keeps the token in memory and reuses it for that org and route until 30 seconds remain.
  The run-expiry sweep leaves it to expire. Revocation immediately invalidates that token, and
  the issuer refuses to return it during its reuse window. Listing and audit disclose only its
  id and metadata. The token stays in the daemon and its gateway requests. It is never issued
  through the API or handed to a runner. The gateway checks the principal and route on every
  request, including when the token predates a route's restriction.
- **Push capabilities.** The daemon issues `push/<org>` for two minutes after it records a signed
  push clearance for a placed container run. Its scope is the org, live run and fence, current
  clearance, gateway route and host, repository, full branch ref, and old and new object IDs.
  `push.request` returns the token in `PushDecision` to the host runner. Heartbeats continue to
  refresh the Pilot proxy's ordinary capability independently. The runner keeps the push token
  in memory and attaches it only to the receive-pack POST to the org gateway. The gateway's
  approval consumes it atomically and records `capability.revoked` with reason `push used`.
  See [cleared Git pushes](gateway.md#cleared-git-pushes).
- **GitHub credentials.** The forge and push capabilities authorize requests to lucy's gateway.
  For an App route the gateway obtains a separate GitHub installation token after that check.
  The installation token stays in gateway memory and the authenticated upstream HTTPS request.
  See [GitHub App authentication](gateway.md#github-app-authentication).
- **Revoke.** The owner revokes one by its id (`capability.revoke`, `lucy capability revoke`),
  recorded as `capability.revoked`; the gateway refuses it from then on. `capabilities.list` and
  `lucy capability ls` show ids, org, run, routes and times, never a token.
- **Where it goes.** The runner keeps the newest token in memory (`runner.Lease.Capability`,
  replaced by each heartbeat's, never serialized or logged). A host run reaches its org's gateway
  through its own gateway socket, `.lucy-gateway.sock` in its 0700 scratch directory (0600), named
  in `LUCY_RUN_GATEWAY`: the runner forwards each request on it to the org's gateway socket (`lucy
  runner --gateway-dir`, the runtime directory's `gateway/` by default), drops any capability or
  forwarding header the run sent, and adds the run's current token, renewed after each heartbeat. So
  the runner never puts the token in the Pilot's process: its environment and the files in its
  directory hold none, which runner tests check, and a call that reaches the org's gateway any other
  way carries no token and is refused. The socket closes when the run ends. Why a socket and not a
  credential helper, a token file or an environment variable, and the risk left, is
  [D13](../decisions/D13-run-gateway-socket.md). Isolation between orgs holds across containers or
  uids: a process of the same uid can open any run socket of that uid, so the daemon serves one host
  org and refuses host leases for any other (`host_org`). Every runner names its org, so no runner
  root spans orgs.
- **In a container** ([D16](../decisions/D16-pilots-in-berth-containers.md)). A run placed in its
  org's container gets its token only from `runner.placed`, once its Pilot proved its placement
  there and the daemon recorded it: no token of an unplaced container run exists, and its lease
  carries neither its goal nor a worktree slot, which come with a proven placement too. The token stays
  with the runner on the host. The run's gateway socket is `<process>.gw` in the runs directory
  mounted into the container, served only to peers in the Pilot's mount namespace, and it adds the
  token as a host run's does. A host Pilot, which lucy runs on fixtures only, shares the daemon's
  uid and can reach the whole daemon API, `runner.lease` and its token included. What the container
  holds against and what is left are in [SECURITY.md](../../SECURITY.md#pilot-isolation).

## Not built yet

- TODO(LUCY-CRED-003): pointing the forge CLI at the run's gateway socket, which a Pilot is given
  in `LUCY_RUN_GATEWAY`. A container Pilot's [model calls](gateway.md#the-model-route) go there.
  A run's token reads the org's ordinary routes, so a forge read route an org adds is a run's
  to read; scoping it to a task that declares it needs it is slice 7a.
