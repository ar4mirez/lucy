---
id: site-install
title: Install and preflight
status: active
version: 2
owner: ar4mirez
requirements: []
---

# Install and preflight

!!! warning "macOS: not yet verified"

    The walkthrough was exercised on Linux x86_64. The installation command also works on
    Linux arm64 and macOS amd64 and arm64.

lucy installs through [mise](https://mise.jdx.dev) from GitHub Releases. Use mise 2026.10.19 or
newer so it can require the GitHub build attestation. To install lucy for normal use:

```sh
MISE_GITHUB_GITHUB_ATTESTATIONS=true MISE_GITHUB_SLSA=true \
  mise use -g github:ar4mirez/lucy@{{ lucy_release }}
```

`lucy self-update` updates it through mise later. See [Upgrade lucy](../how-to/upgrade.md) for
restarts and rollback.

## Make a throwaway space

Start a clean bash in **every** terminal, so your shell's mise hooks stay out of the walkthrough:

```sh
bash --noprofile --norc
```

In terminal **D**, create a private temporary directory and the environment script:

```sh
DEMO="$(mktemp -d /var/tmp/lucy-demo.XXXXXXXX)" || exit
cd "$DEMO" && mkdir -m 700 home config data state cache run tmp secrets audit || exit
mise_dir="$(dirname "$(command -v mise)")"
cat > "$DEMO/env.sh" <<EOF
unset CLAUDE_CONFIG_DIR ANTHROPIC_API_KEY CLAUDE_CODE_OAUTH_TOKEN
export DEMO="$DEMO"
cd "$DEMO" || return
export HOME="$DEMO/home" XDG_CONFIG_HOME="$DEMO/config" XDG_DATA_HOME="$DEMO/data"
export XDG_STATE_HOME="$DEMO/state" XDG_CACHE_HOME="$DEMO/cache" XDG_RUNTIME_DIR="$DEMO/run"
export TMPDIR="$DEMO/tmp"
export MISE_GLOBAL_CONFIG_FILE="$DEMO/config/mise/config.toml"
export MISE_CONFIG_DIR="$DEMO/config/mise" MISE_DATA_DIR="$DEMO/data/mise"
export MISE_CACHE_DIR="$DEMO/cache/mise" MISE_STATE_DIR="$DEMO/state/mise"
export PATH="$mise_dir:/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin"
export LUCY_TOOL="github:ar4mirez/lucy@{{ lucy_release }}"
if lucy_bin_dir=\$(mise where "\$LUCY_TOOL" 2>/dev/null); then
  export PATH="\$lucy_bin_dir:\$PATH"
fi
EOF
printf 'source "%s/env.sh"\n' "$DEMO"
```

Keep the printed `source` command. It contains the exact path to use in every walkthrough terminal.

## Install

In D:

```sh
source "$DEMO/env.sh"
MISE_GITHUB_GITHUB_ATTESTATIONS=true MISE_GITHUB_SLSA=true mise install "$LUCY_TOOL"
source "$DEMO/env.sh"
lucy --version
```

**You see:** `lucy {{ lucy_release }}`. mise checks the package checksum and GitHub build
attestation. Run the printed `source` command in A, B and C now, and later in E when you start
the stand-in reviewer.

### Verify the signature by hand (optional)

This needs cosign and the `gh` CLI. Use a normal shell. The subshell stops if any verification
step fails and prints the new directory so you can remove it afterward.

```sh
(
  set -eu
  verify_dir="$(mktemp -d /var/tmp/lucy-verify.XXXXXXXX)"
  printf 'Verification directory: %s\n' "$verify_dir"
  cd "$verify_dir"
  release="{{ lucy_release }}"
  base="https://github.com/ar4mirez/lucy/releases/download/v$release"
  os="$(uname -s | tr '[:upper:]' '[:lower:]')"
  arch="$(uname -m | sed -e 's/^x86_64$/amd64/' -e 's/^aarch64$/arm64/')"
  archive="lucy_${release}_${os}_${arch}.tar.gz"
  curl -fsSL -O "$base/checksums.txt" -O "$base/checksums.txt.sigstore.json" -O "$base/$archive"
  cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
    --certificate-identity "https://github.com/ar4mirez/lucy/.github/workflows/release.yml@refs/tags/v$release" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
  awk -v archive="$archive" '$2 == archive' checksums.txt > archive.sha256
  test -s archive.sha256
  if [ "$os" = darwin ]; then
    shasum -a 256 -c archive.sha256
  else
    sha256sum -c archive.sha256
  fi
  gh attestation verify "$archive" --repo ar4mirez/lucy \
    --signer-workflow ar4mirez/lucy/.github/workflows/release.yml --source-ref "refs/tags/v$release"
)
```

**You see:** `Verified OK` and `...tar.gz: OK`; `gh attestation verify` exits 0.

## Check the machine

`lucy preflight --check` only reads: it installs and changes nothing. In D:

```sh
lucy preflight --check
```

The table reports missing tools and versions that differ from the pins. Missing `berth` or
`claude-code` in this fresh space is expected. Exit status 1 means at least one check failed.

**You see** a summary like the one from the Linux walkthrough.

```text
summary: 21 pass, 1 warn, 2 fail, 7 unknown
```

Now let preflight install the pinned tools, into lucy's own space. It never changes your mise
config, your shell files or your `PATH`, and never runs `sudo`. Without `--yes` it shows its plan
and asks first.

```sh
lucy preflight --yes
lucy preflight --check
```

The install plan shows the required berth and Claude Code versions. After installation their
inventory rows should pass. Review any remaining failures before continuing. Daemon checks can
show `unknown` until you start it.

**You see** output like this after a fresh install.

```text
installed 2 tools, relinked 0
summary: 23 pass, 1 warn, 0 fail, 7 unknown
```

Next: [first start and first decision](first-start.md).
