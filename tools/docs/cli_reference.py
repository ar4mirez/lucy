"""Capture lucy's release help for the user documentation site."""

import argparse
import re
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
OUTPUT = ROOT / "docs/site/reference/cli"

# Top-level help omits some commands and uses several alternate usage formats.
# Check the release's dispatchers when updating this list for a new release.
GROUPS = {
    "setup": (
        "Installation and daemon",
        "version self-update preflight daemon daemon.stop status events "
        "config config.validate config.status config.reload backup backup.ls",
    ),
    "flights": (
        "Flights and decisions",
        "flights flights.report flights.adopt questions answer decisions decisions.ack approve merge",
    ),
    "runners": (
        "Runners and worktrees",
        "runner runner.host-org runner.drain sandbox sandbox.held sandbox.confirm "
        "worktree worktree.ls worktree.discard",
    ),
    "security": (
        "Gateway, vault and audit",
        "gateway vault vault.set vault.ls vault.rm capability capability.ls capability.revoke "
        "audit audit.verify audit.export proof proof.show proof.verify proof.key.ls proof.key.revoke",
    ),
    "clients": (
        "Sessions and remote devices",
        "attach mcp tui devices devices.ls devices.pair devices.revoke remote remote.ls remote.add replay",
    ),
    "validation": (
        "Checks, bench and shadow",
        "check bench bench.import bench.ls bench.run bench.report shadow shadow.import shadow.ls "
        "shadow.replay shadow.report",
    ),
    "runtime": (
        "Container runtime helpers",
        "pilot-io pilot-checkout git-relay check-stages git-limit",
    ),
}

# 0.17.0 returns usage errors for these invocations. Keep their actual output.
USAGE_ERRORS = {
    "remote.ls": "error: lucy remote ls takes no arguments\n",
    "git-limit": "error: gitsock: git-limit takes ",
}


def capture(binary: Path, command: str) -> str:
    args = command.split(".") if command else []
    result = subprocess.run(
        [binary, *args, "--help"],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        encoding="utf-8",
        timeout=10,
        check=False,
    )
    output = result.stdout
    expected_error = USAGE_ERRORS.get(command)
    if result.returncode != 0 and (
        result.returncode != 2 or expected_error is None or not output.startswith(expected_error)
    ):
        raise SystemExit(f"lucy {' '.join(args)} --help failed:\n{output}")
    if not output:
        raise SystemExit(f"No output from lucy {' '.join(args)} --help")
    return output


def block(output: str) -> str:
    # Pick a fence longer than any backtick run in the literal help text.
    fence = "`" * max(3, 1 + max(map(len, re.findall(r"`+", output)), default=0))
    end = "" if output.endswith("\n") else "\n"
    return f"{fence}text\n{output}{end}{fence}\n"


def page(slug: str, title: str, version: str) -> str:
    path = OUTPUT / f"{slug}.md"
    revision = 1
    if path.exists():
        old = path.read_text(encoding="utf-8").split("---", 2)[1]
        revision = int(re.search(r"^version: (\d+)$", old, re.MULTILINE)[1])
        if f"release: {version}\n" not in old:
            revision += 1
    return f"""---
id: site-cli-{slug}
title: {title}
status: active
version: {revision}
owner: ar4mirez
requirements: []
generated: true
release: {version}
---

# {title}

Captured from lucy {version}. See the [release limits](../../limitations.md) before using these commands.

"""


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version", help="Release version, for example 0.17.0")
    version = parser.parse_args().version
    if not re.fullmatch(r"\d+\.\d+\.\d+", version):
        parser.error("use a release version in MAJOR.MINOR.PATCH form")

    tool = f"github:ar4mirez/lucy@{version}"
    subprocess.run(["mise", "install", tool], check=True)
    install = subprocess.check_output(["mise", "where", tool], text=True).strip()
    binary = Path(install) / "lucy"
    if subprocess.check_output([binary, "--version"], text=True) != f"lucy {version}\n":
        raise SystemExit(f"Expected the lucy {version} release binary")

    root_help = capture(binary, "")
    help_alias = capture(binary, "help")
    intro = page("index", "CLI reference", version)
    intro += "## Commands by topic\n\n"
    for slug, (title, _) in GROUPS.items():
        intro += f"- [{title}]({slug}.md)\n"
    intro += "\n## Global help\n\n" + block(root_help)
    intro += "\n## lucy help\n\n"
    if root_help == help_alias:
        intro += "Shows the same output as [`lucy --help`](#global-help).\n"
    else:
        intro += block(help_alias)
    pages = {"index": intro}

    for slug, (title, commands) in GROUPS.items():
        content = page(slug, title, version)
        seen: dict[str, str] = {}
        for command in commands.split():
            name = "lucy " + command.replace(".", " ")
            content += f"## {name}\n\n"
            output = capture(binary, command)
            if command == "version":
                content += "`--help` prints the version banner.\n\n"
            elif command == "remote.ls" and output.startswith("error:"):
                content += "See [`lucy remote`](#lucy-remote) for usage. The subcommand returns this when passed `--help`.\n\n"
            elif command == "git-limit" and output.startswith("error:"):
                content += "This internal helper returns usage as an error when passed `--help`.\n\n"
            if output in seen:
                shared = seen[output]
                anchor = shared.replace(" ", "-")
                content += f"Shows the same help as [`{shared}`](#{anchor}).\n"
            else:
                seen[output] = name
                content += block(output)
            content += "\n"
        pages[slug] = content

    for slug, content in pages.items():
        if len(content.splitlines()) > 400 or len(content.encode()) > 24 * 1024:
            raise SystemExit(f"{slug}.md exceeds the repository's Markdown size cap")
    for slug, content in pages.items():
        (OUTPUT / f"{slug}.md").write_text(content.rstrip() + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
