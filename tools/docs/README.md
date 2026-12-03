---
id: tools-docs
title: Documentation site tools
status: active
version: 1
owner: ar4mirez
requirements: [LUCY-REPO-004]
---

# Documentation site tools

Run `mise run docs-build` for a strict site build. It reads the committed Markdown.

To refresh the CLI reference for a release, run `mise run docs-cli 0.17.0` from the repository
root, substituting the release version. The task needs mise and Python 3.11 or newer. It installs
the named GitHub release with mise, checks the binary's version and captures its `--help` output.

For a new release, check the command and subcommand list in the generator against the release's
dispatchers. The top-level help can omit commands, and some subcommands share a help block.
Review any exceptions in the generator for commands that return a usage error. If you add or
remove a topic page, update the site navigation and remove the corresponding obsolete page.

Review the generated changes and run `mise run docs-build` before committing the Markdown.
Generation is a release maintenance task and runs separately from CI.
