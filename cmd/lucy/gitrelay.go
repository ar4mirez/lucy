package main

import (
	"fmt"
	"io"
	"os"

	"github.com/ar4mirez/lucy/internal/gitsock"
)

const gitRelayUsage = `Usage:
  lucy git-relay <socket> <service>

git's ext:: transport command for a run's Pilot in its org's container (D16): the run's checkout
names its remote as
  ext::lucy git-relay /run/berth-mounts/lucy/<process>.git %S
with protocol.ext.allow=always, and git runs this to fetch or push. It dials the run's git socket,
mounted into the container, asks for the service (git-upload-pack or git-receive-pack, nothing
else) and relays git's stdin and stdout. The runner on the host serves the run's base only, and a
push lands in the run's quarantine, never in the real repository: it becomes the run's branch only
when lucy's push gate clears it.
`

func runGitRelay(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprint(stdout, gitRelayUsage)
		return 0
	}
	if len(args) != 2 {
		fmt.Fprint(stderr, "error: lucy git-relay needs the socket and the service\nhelp: run `lucy git-relay --help`\n")
		return 2
	}
	if err := gitsock.Relay(args[0], args[1], os.Stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}
