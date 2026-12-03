---
id: site-install
title: Install and preflight
status: active
version: 1
owner: ar4mirez
requirements: []
---

# Install and preflight

!!! warning "macOS: not yet verified"

    Run on Linux x86_64 only.

lucy installs through [mise](https://mise.jdx.dev) from GitHub Releases, for Linux and macOS, amd64
and arm64. Outside this walkthrough, the one line you need is:

```sh
mise use -g github:ar4mirez/lucy@0.16.1
```

`lucy self-update` updates it through mise later, and `lucy self-update --to <version>` rolls back.

## Make a throwaway space

Start a clean bash in **every** terminal, so your shell's mise hooks stay out of the walkthrough:

```sh
bash --noprofile --norc
```

Then, in terminal **D** only, once:

```sh
export DEMO="${DEMO:-$HOME/lucy-demo}"
test ! -e "$DEMO/env.sh" || echo "STOP: $DEMO is left from an earlier run; see step 8"
mkdir -p -m 700 "$DEMO"
cd "$DEMO" && mkdir -p -m 700 home config data state cache run tmp secrets audit
MISE_DIR="$(dirname "$(command -v mise)")"
cat > "$DEMO/env.sh" <<EOF
unset MISE_GLOBAL_CONFIG_FILE MISE_CONFIG_DIR MISE_DATA_DIR MISE_CACHE_DIR MISE_STATE_DIR
unset CLAUDE_CONFIG_DIR ANTHROPIC_API_KEY CLAUDE_CODE_OAUTH_TOKEN
export DEMO="$DEMO"
export HOME="$DEMO/home" XDG_CONFIG_HOME="$DEMO/config" XDG_DATA_HOME="$DEMO/data"
export XDG_STATE_HOME="$DEMO/state" XDG_CACHE_HOME="$DEMO/cache" XDG_RUNTIME_DIR="$DEMO/run"
export TMPDIR="$DEMO/tmp"
export PATH="$DEMO/data/mise/installs/github-ar4mirez-lucy/0.16.1:$MISE_DIR:/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin"
EOF
source "$DEMO/env.sh"
```

In A, B, C and later E (after `bash --noprofile --norc`): `source ~/lucy-demo/env.sh`

## Install

In D:

```sh
mise use -g github:ar4mirez/lucy@0.16.1
lucy --version
```

**You see:** `lucy_0.16.1_<os>_<arch>.tar.gz`, `installed 1 tool`, then `lucy 0.16.1`. mise checks
the checksum and the GitHub build attestation before installing.

### Verify the signature by hand (optional)

This needs cosign 2.4 or newer and the `gh` CLI. Run it in a normal shell:

```sh
mkdir -p /tmp/lucy-verify && cd /tmp/lucy-verify
B=https://github.com/ar4mirez/lucy/releases/download/v0.16.1
OS=$(uname -s | tr A-Z a-z); ARCH=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
curl -fsSLO $B/checksums.txt -O $B/checksums.txt.sigstore.json -O $B/lucy_0.16.1_${OS}_${ARCH}.tar.gz
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/ar4mirez/lucy/.github/workflows/release.yml@refs/tags/v0.16.1" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
if [ "$OS" = darwin ]; then shasum -a 256 --ignore-missing -c checksums.txt; else sha256sum --ignore-missing -c checksums.txt; fi
gh attestation verify lucy_0.16.1_${OS}_${ARCH}.tar.gz --repo ar4mirez/lucy \
  --signer-workflow ar4mirez/lucy/.github/workflows/release.yml --source-ref refs/tags/v0.16.1
```

**You see:** `Verified OK` and `...tar.gz: OK`; `gh attestation verify` exits 0.

## Check the machine

`lucy preflight --check` only reads: it installs and changes nothing. In D:

```sh
lucy preflight --check
```

**You see:** a table ending in a summary with `2 fail`: `berth` and `claude-code` are not installed
in this fresh space. Exit status 1 is expected here.

Now let preflight install the pinned tools, into lucy's own space. It never changes your mise
config, your shell files or your `PATH`, and never runs `sudo`. Without `--yes` it shows its plan
and asks first.

```sh
lucy preflight --yes
lucy preflight --check
```

**You see:** `installed 2 tools` (berth 0.14.0 and Claude Code 2.1.332, about a minute), then
`0 fail`. `unknown` rows for the daemon are normal until you start it. `warn` rows are about your
machine; each says what to do.

Next: [first start and first decision](first-start.md).
