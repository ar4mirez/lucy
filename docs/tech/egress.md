---
id: tech-egress
title: A Pilot run's egress
status: active
version: 5
owner: ar4mirez
requirements: [LUCY-CRED-001, LUCY-CRED-003, LUCY-SBX-001, LUCY-SBX-002]
---

# A Pilot run's egress

What a Pilot's shell in its org's container can reach while its run lives, besides the run's git socket ([sandbox-pilots](sandbox-pilots.md)): the run's gateway socket, and the container's network. lucy narrows both to what the run needs. The gateway side is built and enforced. The network side uses held narrowings through `sandbox.Egress` when berth and the running image support them.

## The run's gateway token

A run's [capability](capability.md) covers its org's ordinary routes and only reads through them, but for its model calls (`Server.issueRunCapability`):

- **Its routes.** The token's routes are the org's ordinary routes: every route not marked `for: daemon` or `for: push`, the [model route](gateway.md#the-model-route) among them. A route marked `for: daemon` or `for: push` is never on it, so the daemon's forge route and the push route are refused to a run with `capability refused: not for this org or route`. Each route's own `allow` rules still bound what a run reaches through it, and a run reaches only its own org's gateway.
- **Read-only, for every run.** Every run's token, a ship run's as much as a research run's, is read-only: on any of its routes it allows GET and HEAD, and POST only to the two model calls on the model route (`/v1/messages` and `/v1/messages/count_tokens`). Anything else a route's rules allow, a forge route's POST, PUT, PATCH or DELETE as much as the model API's batches or files, is refused as `read-only`. A ship run delivers its work through its git socket and the push gate, and the daemon opens its pull request through its own `for: daemon` route, so no run needs a write of its own.
- **No forge write is reachable.** A Pilot's shell can call the run's gateway socket as its harness does. Through it, it reaches no forge write: an ordinary route only reads, a `for: daemon` or `for: push` route needs a capability lucy never gives a run, and no ordinary route may name `git-receive-pack` ([gateway](gateway.md)).
- **Model calls are metered against the run.** The gateway cannot tell the harness's model calls from a shell's in the same container: both come over the same socket with the same token. Nor can any binding lucy could add: the shell is the harness's child, under the same user in the same container, so a harness-only socket, credential or file descriptor is one the shell can read too (`/proc/<pid>/environ`, inherited descriptors), and refusing the shell's calls would only look enforced. Refusing them needs berth to run the harness apart from its shell. So a shell's model call is not refused, but it is recorded as the harness's are. Each forwarded call is a `gateway.forwarded` event on the org's `gateway/<org>` stream that names the run and the token's id, after a recorded policy decision that names the run, so every model call a run makes, whoever in the container made it, is counted against that run. The token dies with the run's lease, and never lives past four hours from the lease's first token or from the owner's latest answer ([capabilities](capability.md)).

Every refusal is a `gateway.denied` event with the run, the token's id and the reason.

## The run's network

The org's berth container normally has its firewall allowlist (`berth fw allow`). The run can take a subset of that list from its Runway.

- **`spec.egress`** accepts up to 64 lowercase domain names or provider presets such as `@go`. A domain covers itself and every name under it, and a leading `*.` means the same: `example.com` also opens `upload.example.com`. Duplicate entries and invalid sets refuse the run. An empty list blocks outbound network access. The mounted model, git and gateway sockets still work. An absent set, or a runner without the Runway, leaves the org's firewall as it is, on or off, and the run records why. `lucy runner --require-egress` refuses either case.
- **Work starts only after confirmation.** After the placement probe, which receives no goal or checkout, the runner asks berth to narrow the org before starting the Pilot or a check. Review-only and validation runs also narrow before their checks. The holder is a stable name derived from the org and the full run ID, including its generation. The run records the set once berth reports that holder and set applied. The org allowlist and the owner's separate narrowing remain ceilings. Check stages can use berth's fixed loopback egress proxy from the image while keeping their fresh home and package caches.
- **An unsupported provider is recorded.** An older berth server reports the endpoint missing. An older image answers 501 with `unsupported`. In either case the org's firewall stays as it is, on or off. The run's record names the requested set, says it is not in force, and describes the network as for a run without a set (below). Owners can opt into refusal with `--require-egress`. An unknown org, a refused host, state conflicts and other failures refuse the run even without the flag.
- **Uncertain results refuse the run.** Berth can wait two minutes for another write before applying its own. The runner keeps its 30-second deadline, capped by the lease expiry, because its startup path also tends lease renewals. A lost answer or a 200 without the expected applied hold leaves no permission to start. The runner attempts a holder-specific lift on a separate deadline because berth may still finish an accepted change. It logs any unconfirmed lift.
- **Recovery preserves the boundary.** Normal teardown lifts after work stops, and a run's result is reported only once the lift is confirmed or its 30-second attempt has ended and been logged. Until then the run keeps its lease, and the runner leases nothing more for the org. A drain also waits for the lifts of dropped runs. A stopping runner reports unfinished runs lost after its five-second grace, then waits up to two minutes for their containers to be released. Lease recovery restores or retires leases from the event log. A hold left by a terminated runner survives on the berth host, including across a container recreate, and can outlast its lease. The next run with a declared set must obtain confirmation of its own replacing hold. A late lift of the earlier hold leaves that new hold in force. A Runway without a set, or a runner without the Runway, inherits the firewall already in effect, including a stale hold. lucy neither lifts that hold nor refuses the run, but reads the egress state for up to five seconds and names the holder and set in the run's record, says its package downloads may fail and gives the commands below. When the firewall is off (`berth fw off <org>`) and no hold is enforced, the record says the outbound network is unrestricted. A state berth could not confirm, or one lucy does not know, is named, and a failed read is noted in the record. From an older berth server without the endpoint, the record says only that the existing firewall applies. `lucy preflight --check` reports held sets and holders even while their containers are down. The owner can inspect the hold with `berth fw show <org>` and can clear it with `berth fw unnarrow <org>`, which also clears any owner's narrowing.

## The berth dependency

Lucy uses berth's API v1 operations for a held narrowing. The pinned berth 0.18.0 and its image support them. The image can be checked through the API. Berth closes the host bridge and sends session HTTPS traffic through its local proxy, which checks the TLS server name. The mounted Unix sockets for the gateway and git relay stay available. After upgrading the server, recreate an org on the new image when its work has finished. [Container upgrade](../runbooks/containers.md#enable-held-egress)

| Operation | Behaviour |
|---|---|
| `PUT /v1/orgs/{org}/egress/{holder}` | With write scope, replaces any held list with `{"hosts": [...]}` within the org's allowlist. A 200 reports the applied list, its holder and the active firewall state. Open connections to excluded destinations are cut. An error can leave an earlier or tighter hold in place. |
| `DELETE /v1/orgs/{org}/egress/{holder}` | With write scope, lifts only that holder's narrowing. A different holder or no hold returns 200 with the current state and leaves it unchanged. |
| `GET /v1/orgs/{org}/egress` | With read scope, returns the active state, image support and any narrowing, including a held list that will apply when a down container starts. |

Holders are public identifiers. A caller with write scope can replace the hold or lift it by naming its holder. Do not give a Pilot access to berth's API.

## What is left

- **Model calls from the shell are allowed and metered.** The harness and its child shell share the run's socket and capability. Both can send data to the model. Separating them would require the runtime to isolate the harness from its shell.
- **A reachable host can receive anything the shell sends it.** The set bounds destinations. A package registry may receive data in request paths, headers and bodies. An ordinary gateway route can still be read within its own rules.
- **DNS follows the held set.** Berth refuses lookups outside the set and permits names under allowed domains, as well as the domains themselves. A lookup under an allowed domain can carry data to that domain's operator.
- **Processes share the org's container.** See [SECURITY.md](../../SECURITY.md#what-is-left) for limits on what the Pilot and checks can isolate from one another.
- **Proof.** CI's Linux Pilot isolation job requires held egress on real berth 0.18.0. Placed Pilot shells reach the HTTPS host in their own Runway's set and get a proxy refusal for the other otherwise allowlisted host. The test checks that two live runs hold distinct sets in their own orgs, that Pilot and bot checks download a fresh npm package through the allowed registry, and that each org returns to its allowlist after its Pilot exits. Contract and runner tests cover the older-berth fallback, unconfirmed writes and holder-specific cleanup. [Pilot isolation proof](../security/pilot-isolation-proof.md)
