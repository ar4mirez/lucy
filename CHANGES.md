---
id: changes
title: Changes
status: active
version: 200
owner: ar4mirez
requirements: [LUCY-REPO-005]
---

# Changes

Changes since the last release. When a version is cut, its section moves to
`docs/changes/<version>.md` and a fresh `## Unreleased` starts here ([rotation](docs/changes/README.md)).

## Unreleased

- `lucy tui` has a new look and a key page. Colours are neon violet and pink, in a dark or light version after the terminal's background; `--theme dark|light|mono` picks one, and `NO_COLOR` set to any non-empty value turns colour off. Every flight, run and decision state is a glyph and its word, with `--ascii` for plain characters. `?` lists every key, and the footer is drawn from the same keymap; every earlier key does what it did. The decisions view now shows each decision's state, and a finished run's title shows its state as a glyph and word.
