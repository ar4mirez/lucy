package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const handbackUsage = `Usage:
  lucy handback [--socket <path>] <org> <class> [--json]
  lucy --remote <name> handback <org> <class> [--json]

Give back a class lucy held. The daemon grounds its flights and keeps any unlanded slots.
The hand-off table lists each flight's state, branch, pushed head, pull request and unpushed
slots. Use --json to print the same data as JSON. A repeat prints the original table.
Requires decide or admin scope.
`

func runHandback(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("handback", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	asJSON := fs.Bool("json", false, "")
	pos, code, ok := parseInterleaved(fs, args, handbackUsage, "lucy handback --help", stdout, stderr)
	if !ok {
		return code
	}
	if len(pos) != 2 {
		fmt.Fprint(stderr, "error: lucy handback needs an org and a class\nhelp: run `lucy handback --help`\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	out, err := c.Handback(ctx, api.HandbackParams{Org: pos[0], Class: pos[1]})
	if err != nil {
		return callFailed(err, c, stderr)
	}
	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(out); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "handed_back: %s\n", untrusted(out.Org+"/"+out.Class))
	if len(out.Flights) == 0 {
		fmt.Fprintln(stdout, "flights[0]: none")
		return 0
	}
	fmt.Fprintf(stdout, "flights[%d]{flight,state,branch,pushed_head,pull_request,unpushed_slots}:\n", len(out.Flights))
	for _, flight := range out.Flights {
		slots := make([]string, 0, len(flight.UnpushedSlots))
		for _, sl := range flight.UnpushedSlots {
			slots = append(slots, fmt.Sprintf("%s/%d", sl.Repo, sl.Slot))
		}
		fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%s\n", untrusted(flight.Flight), csv(flight.State), untrusted(flight.Branch),
			untrusted(flight.PushedHead), untrusted(flight.PullRequest), untrusted(strings.Join(slots, " ")))
	}
	return 0
}
