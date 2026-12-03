---
id: runbook-github-forge-live
title: Run the live GitHub forge test
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-CRED-001, LUCY-CRED-003, LUCY-VAL-009]
---

# Run the live GitHub forge test

The owner runs this test by hand after slice 11c.6. It makes real changes to a throwaway
repository and is excluded from CI. The daemon runs with its normal takeover gate. The test
drives the GitHub adapter through the real gateway on isolated state, with a test Tower supplying
a proof of the throwaway head. The owner's Git credential performs the test pushes.

## Prepare

1. Create a throwaway repository with a `main` branch, Actions and issues enabled, squash merges
   enabled, and no protection rules or rulesets. Choose a repository and account plan that can
   enforce rulesets. Use an owner login with administrative access in `gh-axi` and working
   HTTPS Git authentication. Use a fresh repository for each run.
2. Install a GitHub App only on that repository, with the permissions in
   [D18](../decisions/D18-forge-client.md#github-app-authentication-11c6). Give it no ruleset
   bypass. Configure the gateway's App authentication for the test vault. For manual credential
   provisioning, the owner puts a short-lived installation access token for the throwaway
   repository in the route's vault entry by hand using `lucy vault set` via stdin. Keep the
   credential in the vault and provide the vault passphrase through an owner-only file.
3. In the throwaway repository, commit this workflow as `.github/workflows/forge-live.yml` on
   `main`. Push it and let its check go green.

   ```yaml
   name: Forge live
   on: push
   permissions: {}
   jobs:
     check:
       name: forge-live
       runs-on: ubuntu-latest
       steps:
         - run: "true"
   ```

4. Save a gateway AdapterBinding for the test in a private file. Set `identity` to the installed
   App's bot login and replace `OWNER/REPOSITORY` with the throwaway repository. Configure the
   App credential on the route as described above.

   ```yaml
   apiVersion: ai-sdlc.io/v1alpha1
   kind: AdapterBinding
   metadata: {name: gateway, namespace: forge-live}
   spec:
     interface: SecretStore
     type: lucy-gateway
     version: 1.0.0
     config:
       forge: github
       identity: example-app[bot]
       routes:
         - name: github
           for: daemon
           upstream: https://api.github.com
           credential: github-forge
           prefix: "Bearer "
           allow:
             - {methods: [GET, POST, PUT, PATCH], path: /repos/OWNER/REPOSITORY}
             - {methods: [POST], path: /graphql}
   ```

## Run

From the lucy checkout, build the binary and set the test inputs. Substitute the paths for the
private files and vault created above. The test creates the capture directory and uses the
default daemon socket within an isolated runtime directory.

```sh
mise run build
scratch=$(mktemp -d "$PWD/.forge-build.XXXXXX")
state=$(mktemp -d)
export LUCY_FORGE_LIVE_REPO=OWNER/REPOSITORY
export LUCY_FORGE_LIVE_CONFIRM="$LUCY_FORGE_LIVE_REPO"
export LUCY_FORGE_LIVE_LUCY="$PWD/bin/lucy"
export LUCY_FORGE_LIVE_BINDING="<absolute binding file>"
export LUCY_FORGE_LIVE_VAULT="<absolute test vault directory>"
export LUCY_FORGE_LIVE_PASSPHRASE="<absolute vault passphrase file>"
export LUCY_FORGE_LIVE_CAPTURES="$state/responses"
GOFLAGS=-p=2 GOTMPDIR="$scratch" go test -tags live -count=1 -v \
  -exec "env GOTMPDIR=$state TMPDIR=$state" \
  ./internal/daemon -run '^TestGitHubForgeLive$' -timeout 15m
```

The test pins the required check to the Actions integration that ran the seed check. It opens a
pull request through the App, waits for green, pushes a new commit between the update-branch
pre-read and the request, and expects `ErrHeadMoved`. It waits for the new head's check, then
merges that head on the Tower's clearance and discards the successful reply. A new Tower
recovers the merge from GitHub's recorded App attribution. Finally the test verifies that the
merge closed the issue and that the App reopened it.

## Refresh fixtures

The capture directory contains numbered gateway response bodies with the method, endpoint
suffix and HTTP status in the filename. Use the captures to refresh the minimal
[forge fixtures](../../internal/forge/github/testdata/README.md). Keep the fields the client
reads and the error shape the race returned. Replace repository names, logins, user text,
account and integration identifiers, and object IDs with synthetic values. Keep relationships
between heads, merge commits and pinned checks consistent. The live run normally returns one
page for short lists. Keep the synthetic continuation pages that exercise pagination.
Review the fixture diff and run the offline forge tests before committing. Dispose of the
throwaway repository and keep raw captures out of the checkout.
