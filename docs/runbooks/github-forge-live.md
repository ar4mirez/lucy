---
id: runbook-github-forge-live
title: Run the live GitHub forge test
status: active
version: 2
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
   bypass. Generate an RSA private key for the App and save the PEM download to private RAM-backed
   temporary storage for the vault import. Use an owner-only passphrase file outside the test vault
   and lucy's data directory.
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

4. From the lucy checkout, build the binary and start an isolated daemon to audit the two vault
   writes. Set `pass_file` and `key_download` to the passphrase file and temporary PEM download.
   Enter the numeric App ID from the App settings at the prompt. Remove the temporary PEM after
   the vault stores it.

   ```bash
   scratch=$(mktemp -d "$PWD/.forge-build.XXXXXX")
   state=$(mktemp -d)
   GOFLAGS=-p=2 GOTMPDIR="$scratch" mise run build
   export XDG_RUNTIME_DIR="$state/runtime"
   export XDG_DATA_HOME="$state/data" XDG_STATE_HOME="$state/state" XDG_CONFIG_HOME="$state/config"
   mkdir -m 700 "$XDG_RUNTIME_DIR" "$XDG_DATA_HOME" "$XDG_STATE_HOME" "$XDG_CONFIG_HOME"
   bin/lucy daemon &
   provision_pid=$!
   until bin/lucy status >/dev/null 2>&1; do
     kill -0 "$provision_pid" || exit 1
     sleep 1
   done
   printf 'GitHub App ID: '
   IFS= read -rs app_id
   printf '\n'
   printf '%s\n' "$app_id" | bin/lucy vault set --dir "$state/vault" \
     --passphrase-file "$pass_file" --org forge-live github-app-id
   unset app_id
   bin/lucy vault set --dir "$state/vault" --passphrase-file "$pass_file" \
     --org forge-live github-app-key < "$key_download"
   bin/lucy daemon stop
   wait "$provision_pid"
   ```

5. Save a gateway AdapterBinding for the test in a private file. Set `identity` to the installed
   App's bot login and replace both `OWNER/REPOSITORY` values with the throwaway repository. The
   gateway looks up the installation for that repository and mints its token when needed.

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
           githubApp:
             appIdEntry: github-app-id
             privateKeyEntry: github-app-key
             installation: repository
             identityRepository: OWNER/REPOSITORY
           allow:
             - {methods: [GET, POST, PUT, PATCH], path: /repos/OWNER/REPOSITORY}
             - {methods: [POST], path: /graphql}
   ```

## Run

In the same shell, set the test inputs. The test creates the capture directory and uses the default
daemon socket within its own isolated runtime directory.

```sh
export LUCY_FORGE_LIVE_REPO=OWNER/REPOSITORY
export LUCY_FORGE_LIVE_CONFIRM="$LUCY_FORGE_LIVE_REPO"
export LUCY_FORGE_LIVE_LUCY="$PWD/bin/lucy"
export LUCY_FORGE_LIVE_BINDING="<absolute binding file>"
export LUCY_FORGE_LIVE_VAULT="$state/vault"
export LUCY_FORGE_LIVE_PASSPHRASE="$pass_file"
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
throwaway repository, the temporary test vault and the build scratch when finished. Keep raw
captures out of the checkout.
