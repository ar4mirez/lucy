---
id: site-how-to-flight-log
title: Read the flight log and usage
status: active
version: 2
owner: ar4mirez
requirements: []
---

# Read the flight log and usage

```sh
lucy flights
lucy events --run 'example-org/example-flight#1'
lucy proof show 'example-org/example-flight#1'
```

- **Flight totals.** `lucy flights` shows the number of runs and adds up the `tokens` and `cost`
  across them. Tokens include input, output, cache reads and cache writes. Cost is in US dollars,
  as reported by the harness. Corrected Claude Code output counts apply to runs recorded with
  lucy {{ lucy_release }}.
- **Run events.** Get the run ID from the Runs view in `lucy tui`. Replace the example
  `<org>/<run>` with that ID. `lucy events --run` lists run events oldest first. Look for
  `usage` rows for token details. Use `--after` with the last sequence number to see the next
  page. A recorded push proof includes the check results for the commit.
- **Signed flight log.** For a run with a recorded push proof, `lucy proof show` prints the
  signed [Flight log](../concepts.md#pre-flight-check-flight-log-and-takeoff), including the
  commit and `verified: true` when its signature verifies. Try it on the
  [coding fixture](../get-started/finish.md#the-signed-proof-of-the-push).
