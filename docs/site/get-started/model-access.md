---
id: site-model-access
title: Give the Pilot model access
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Give the Pilot model access

A **Pilot** is the Claude Code agent lucy starts for a task. It does not use your own Claude
login or your `ANTHROPIC_API_KEY`. You give it access once, in one of two places:

| Used by | How | Needed for |
|---|---|---|
| [Host login](#log-the-host-pilot-in) | Log Claude Code in, in a home directory lucy keeps for your org | A Pilot on your machine |
| [Vault and gateway](#store-a-credential-for-the-gateway) | Store a token or key in lucy's encrypted vault | The model review of a [coding Flight](coding-flight.md), and [container Pilots](../how-to/containers.md) |

Do the host login now. Store the credential when the coding Flight asks for it.

Both accept a **Claude subscription** or an **Anthropic API key**.

## Log the host Pilot in

These pages use one organisation called `acme`. Its Pilots share a home directory of their own.
Set the variables from [Install](install.md#where-lucy-keeps-things), then:

```sh
ORG_HOME="$LUCY_DATA/runner/acme/home"
(umask 077; mkdir -p "$ORG_HOME")
org_claude() {
  env -u CLAUDE_CONFIG_DIR -u ANTHROPIC_API_KEY -u CLAUDE_CODE_OAUTH_TOKEN \
    HOME="$ORG_HOME" "$LUCY_DATA/bin/claude" "$@"
}
```

Then run **one** of these:

=== "Claude subscription"

    ```sh
    org_claude auth login --claudeai
    ```

=== "Anthropic API key"

    ```sh
    org_claude auth login --console
    ```

    This signs in to the Anthropic Console and bills API usage. lucy does not pass an
    `ANTHROPIC_API_KEY` variable to a host Pilot, so a pasted key is not used here.

A browser opens, or a URL to copy is printed. Check the result:

```sh
org_claude auth status
```

**You see** `"loggedIn": true`. To switch accounts, run `org_claude auth logout`, then log in
again.

!!! note "macOS"

    Claude Code may keep this login in your Keychain. This has not been verified on a Mac.

## Store a credential for the gateway

The **gateway** is a small lucy process that holds your org's credentials and adds them to
requests, so no agent ever sees them. You need a value to store:

- **Subscription:** run `"${XDG_DATA_HOME:-$HOME/.local/share}/lucy/bin/claude" setup-token` and copy the
  token it prints.
- **API key:** create one in the [Anthropic Console](https://console.anthropic.com/).

The [coding Flight](coding-flight.md#2-describe-the-repository-its-checks-and-its-reviewer)
writes the gateway route for your kind and stores the value.

Next: [run your first Flight](first-flight.md).
