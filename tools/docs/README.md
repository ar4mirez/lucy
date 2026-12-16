---
id: tools-docs
title: Documentation site tools
status: active
version: 5
owner: ar4mirez
requirements: [LUCY-REPO-004]
---

# Documentation site tools

Run `mise run docs-build` for a strict site build. MkDocs replaces `{{ lucy_release }}` in the
committed Markdown with the release in `lucy-release.txt`. Use the placeholder for prose,
command examples, download URLs and release links. The build rejects literal lucy versions
in site pages (a version right after `berth ` is berth's, and passes) and needs neither Git tags nor a network request to resolve the release.

## Publishing

Before the first deployment, select **GitHub Actions** as the source under **Settings → Pages** in
the repository. The docs workflow runs a strict MkDocs build for pull requests that change the site,
its configuration, the docs tools, or the workflow itself. Each push to `main` builds and publishes
the site at <https://ar4mirez.github.io/lucy/>.

## Updating the CLI reference

To refresh the CLI reference, run `mise run docs-cli <version>` from the repository root with the
published release version in MAJOR.MINOR.PATCH form. The task needs mise and Python 3.11 or newer.
It installs the named GitHub release with mise, checks the binary's version, captures its
`--help` output and writes the site's release pin. Commit the pin together with the generated
pages.

When changing help before a release, use the current site pin to build and capture the new help.

```sh
version=$(cat tools/docs/lucy-release.txt)
LUCY_VERSION="$version" mise run build
mise run docs-cli "$version" --binary bin/lucy
```

For a new release, check the command and subcommand list in the generator against the release's
dispatchers. The top-level help can omit commands, and some subcommands share a help block.
Review the generator's usage-error exceptions. If you add or
remove a topic page, update the site navigation.

Review the generated changes and run `mise run docs-build` before committing the Markdown.
Generation is a release maintenance task and runs separately from CI.
