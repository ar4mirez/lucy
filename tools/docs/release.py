"""Render the documented lucy release in prose, links and command examples."""

import re
from pathlib import Path

from mkdocs.config.defaults import MkDocsConfig
from mkdocs.exceptions import PluginError
from mkdocs.structure.pages import Page

RELEASE_FILE = Path(__file__).with_name("lucy-release.txt")
TOKEN = "{{ lucy_release }}"
VERSION = r"\d+\.\d+\.\d+"
VERSION_END = r"(?![A-Za-z\d]|\.\d)"

# Catch bare pre-1.0 versions as well as lucy-specific pins and tags. Exclude IP addresses, and
# berth's version, which lucy's own help names.
LITERAL_RELEASE = re.compile(
    rf"(?:\blucy(?:[ _-]|[ \t]+version[ \t]+)|github:ar4mirez/lucy@|"
    rf"\bself-update --to |(?<![\w.])v){VERSION}{VERSION_END}"
    rf"|(?<![A-Za-z\d.])(?<!berth )v?0\.\d+\.\d+{VERSION_END}"
)


def on_page_read_source(*, page: Page, config: MkDocsConfig) -> str:
    """Use a pin captured with the CLI reference so the build needs no network."""
    release = RELEASE_FILE.read_text(encoding="utf-8").strip()
    if not re.fullmatch(VERSION, release):
        raise PluginError("tools/docs/lucy-release.txt must contain a MAJOR.MINOR.PATCH release")

    source = page.file.content_string
    match = LITERAL_RELEASE.search(source)
    if match:
        line = source.count("\n", 0, match.start()) + 1
        raise PluginError(
            f"{page.file.src_uri}:{line}: literal release {match.group()!r}. "
            f"Use {TOKEN} for the documented lucy release ({release})."
        )
    return source.replace(TOKEN, release)
