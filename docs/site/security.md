---
id: site-security
title: Security
status: active
version: 8
owner: ar4mirez
requirements: [LUCY-CRED-001, LUCY-CRED-002, LUCY-CRED-003, LUCY-CRED-004, LUCY-CRED-005, LUCY-POL-001, LUCY-POL-003, LUCY-POL-004, LUCY-POL-005, LUCY-RUN-012, LUCY-SBX-001, LUCY-SEC-004, LUCY-SPEC-009, LUCY-VAL-005, LUCY-VAL-009]
---

# Security

lucy treats the Pilot that works on your task as untrusted. A Pilot can make a mistake, be
compromised, or follow instructions planted in a repository, issue, pull request or tool result.
lucy keeps its credentials outside the Pilot, puts policy checks in front of repository writes,
and uses a container boundary to protect access to your machine. The daemon's policy uses the
source of each input to determine its trust. Text from a Pilot or an external source cannot
grant permission, even if it claims you approved an action.
[Threat model](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/decisions/D12-threat-model.md)

!!! warning "No class is taken over by default"

    A ship Flight on a real repository needs an owner-approved takeover of its class on that
    Runway and remote. When evidence regresses, suspension blocks new dispatch and merges.
    Handback closes the class's gate before grounding its Flights. An authorized transfer that
    already reached GitHub can still finish.
    [Work on a real repository](how-to/takeover.md)

## Where credentials live

lucy's vault encrypts credentials at rest using AES-256-GCM with a separate key for each org.
The vault encrypts those keys with a key derived from your passphrase. lucy keeps neither the
passphrase nor the derived key on disk. Enter the passphrase at the hidden terminal prompt or
supply `--passphrase-file` with a file readable only by its owner and kept outside lucy's data
directory. The flag takes the file's location. `lucy vault set` reads the credential value from
standard input. lucy {{ lucy_release }} has no passphrase reset or change command. Losing the passphrase means
losing access to the sealed credentials. [Store secrets in the vault](how-to/vault.md)

When using a stored credential, the org's gateway reads it outside the Pilot's container. lucy
keeps vault values and the passphrase out of command-line arguments, environment variables and
logs. The runner keeps its run token in memory and adds it to gateway requests on the Pilot's
behalf. The Pilot gets a socket, with no token in its process, environment or files. A run token
carries permission to use the gateway. It contains no upstream credential. Anyone running code
as your user can open the local daemon socket and may be able to read the unlocked gateway's
memory or a passphrase file. [Vault design](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/vault.md)

## What the gateway authorizes

A run's **capability** is scoped to its org, its current runner lease, and the org's ordinary
routes (never the daemon's or the push route). Every run's capability permits only GET, HEAD and model calls, so no forge write is
reachable from a run. The daemon records issuance and
revocation and stores a hash of the token. A run token expires within five minutes. Heartbeats
replace it and invalidate the previous token, up to four hours from when the lease's first
token was issued or from the owner's latest answer to the run. Access ends when the run stops, finishes or loses its lease. You can list and
revoke capabilities by ID with `lucy capability ls` and `lucy capability revoke`. Any process in
the run that can use its socket can exercise the permissions the run still holds. In {{ lucy_release }},
lucy makes every run token read-only; a shell in the run can still read through the org's
ordinary routes and call the model, and each use is recorded against the run. While a run lives, its container's network is narrowed to its
Runway's `spec.egress`, which needs a berth server and a running image that support held narrowings.
Without them the org's firewall stays as it is: its allowlist, or an unrestricted network if you
turned the firewall off. `lucy runner --require-egress` refuses the run instead.
[Run egress](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/egress.md)
[Capability scope and lifetime](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/capability.md)

The gateway checks the capability before reading a credential or resolving the upstream and
checks it again when authorizing use. A route limits requests to an allowlisted HTTPS host,
methods and paths. The gateway refuses private, link-local and metadata addresses, follows no
redirects, and scrubs echoed credentials from responses. Requests forwarded to upstream routes require a recorded clearance. The gateway also has a
separate administrative path for proof signing.
[Gateway checks](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/gateway.md)

- **Daemon-only GitHub routes.** The daemon uses its own two-minute capability, which Pilots
  and runners cannot obtain. Every forge write on these routes requires a recorded clearance
  for the same org, repository, operation and target. Merge and branch update requests carry
  the expected head commit to GitHub. Pull request creation checks the observed head but sends
  a branch name to GitHub, so that branch can move after lucy's check. GraphQL is query-only on
  these routes.
  [Forge decisions](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/gateway.md#forge-decisions)
- **Single-use Git pushes.** A placed Pilot can send a proposed commit to quarantine. For a
  cleared GitHub push, the host runner gets a separate, revocable capability that lasts up to
  two minutes. It allows one update for the current clearance and lease, bound to the repository,
  the run's branch, and the exact old and new commit IDs. The runner keeps it out of Git's
  arguments, environment and configuration and out of the Pilot's container. The gateway spends
  the capability before forwarding. GitHub validates the pack and checks the old tip. Revocation
  cannot recall a transfer already authorized. A lost reply can leave the result unknown, and
  the spent capability cannot repeat the request.
  [Cleared Git pushes](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/gateway.md#cleared-git-pushes)
- **GitHub App sign-in.** The gateway reads the App's private key from the vault to sign a
  short-lived assertion and exchanges it for a GitHub installation token restricted to one repository.
  GitHub issues one-hour tokens. The gateway keeps them in memory, verifies scope and expiry,
  and stops reusing them before expiry. The App's credentials stay out of run tokens, Pilot
  processes and logs.
  [GitHub App authentication](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/gateway.md#github-app-authentication)

## What the Pilot's container isolates

Container placement requires Linux, a berth container configured for the org and a dedicated
mount for the run's sockets. The runner stays on the host. The daemon verifies signed placement
for the Pilot and each check process before the runner relays their I/O or serves their Git
sockets. The Pilot gets gateway access only after placement. The Git and gateway sockets accept
peers in the verified mount namespace. lucy exposes the run's sockets without mounting the
daemon socket, database, host home or vault. The Pilot gets a clone of the run's base and sends
branch updates to quarantine for the host runner to pick up. The daemon permits one live run
per org container, including validation runs.
[Run Pilots in containers](how-to/containers.md)

The runtime and your own mounts and network configuration set the boundary. lucy does not
verify what else you mount or where the container can connect. A rootless container escape can
reach the daemon's user account. Host Pilots run local fixture or repository-free research Flights.
They share that account, which can use the entire daemon API and read host credentials.

Only a ship Pilot proven to be in its org's container may run shell commands. Its shell can reach
whatever the run and the container can: the run's gateway routes and the container's network.
lucy has no per-run network control. Within a container, the Pilot can
still interfere with a check running as the same user, even with fresh homes, temporary
directories and caches for checks. A check may read a tool or file the Pilot changed. The plan
for the first takeover requires owner approval and green GitHub checks. Checks need a stronger
boundary before autonomous merges or a second class of work. A Pilot's checkout also remains
available to later runs in the same container.
[Isolation limits](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/SECURITY.md#pilot-isolation)

## What waits for your approval

The default `owner` merge posture requires your explicit approval. In every posture, the
fixed list requires your approval before merging changes classed as destructive, irreversible,
security-sensitive, affecting production, billing, credentials, data migrations or access
across orgs, or requiring a judgment call. A change anywhere under `.github/workflows` is
security-sensitive, including a file moved into or out of that directory. If GitHub returns
an incomplete file list, lucy also requires workflow approval. Silence or a timeout grants
nothing. Approval applies to the action and the facts you approved, including the head and
base of a merge. A merge still requires green, reported checks, verified proof of the exact
head and no unintended issue closures.
[Merge policy](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/merge.md)

## What the audit trail records

lucy's hash-chained audit trail records who requested a privileged action, the rule and decision,
and any approval it used. Gateway records include the route, method, redacted path, upstream
host, run and capability IDs, policy decision and outcome. Vault changes record the entry name,
operation and result. These records omit credential values and raw capability tokens. Gateway
records omit query strings and bodies. For shell and fetch requests, policy records keep a
redacted, truncated description and a digest in place of the original input. Run
`lucy audit verify` to check the chain. [Audit and log data](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/SECURITY.md#audit-and-log-data)

## Limit what a compromise can reach

- Use a dedicated GitHub App installed only on the repositories it serves. For lucy's full forge
  workflow, grant repository write access to Contents, Pull requests, Issues and Workflows, and
  read access to Checks, Commit statuses and Metadata. Keep the App off ruleset bypass lists so
  GitHub enforces required checks at merge. A compromised daemon can issue forge capabilities.
  Recorded clearances constrain those writes while the policy log remains trusted.
  [GitHub App permissions](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/decisions/D18-forge-client.md#github-app-authentication-11c6)
- Rotate the App private key. Store the replacement in the vault and restart the gateway to use
  it immediately. A compromised gateway can read its unlocked credentials and mint tokens for
  repositories where the App is installed. A copied installation token retains its GitHub
  permissions until expiry or revocation. Replacing the key in the vault leaves GitHub in control
  of tokens already issued. [Vault key handling](https://github.com/ar4mirez/lucy/blob/v{{ lucy_release }}/docs/tech/vault.md)
- Use throwaway repositories and test credentials for experiments. Use a practice repository for a
  first Flight and a throwaway GitHub repository to try the forge route.
  [Run an org gateway](how-to/gateway.md#configure-the-github-forge-route)

## Report a vulnerability

Use GitHub's private vulnerability reporting from the repository's Security tab. Include the
affected version or commit, steps to reproduce the issue and its expected impact. Follow the
[repository security policy](https://github.com/ar4mirez/lucy/blob/main/SECURITY.md).
