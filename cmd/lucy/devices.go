package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const devicesUsage = `Usage:
  lucy devices ls [--socket <path>]
  lucy devices pair [--socket <path>] --name <name> [--scopes <s,s>]
  lucy devices revoke [--socket <path>] <id>

The devices paired with lucy's remote transport (LUCY-VIEW-006): each one's id, name and scopes,
and whether you revoked it. A device's credential is kept only as its SHA-256 and is never shown
again; revoking a device stops its credential working at once, on every call, and is recorded.
A device never holds the admin scope, so only you, on this machine, list or revoke devices.

The remote transport is off until config.toml names its addresses, loopback or tailnet only:

  [remote]
  listen = "127.0.0.1:7443, 100.101.102.103:7443"

lucy status shows where it listens and the fingerprint of its certificate, which a device pins.
lucy devices pair offers a one-time code that pairs one device (see lucy devices pair --help);
lucy devices ls shows each device's pairing time and when it last called the API, to the hour.
`

func runDevices(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "error: lucy devices needs ls or revoke\nhelp: run `lucy devices --help`\n")
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, devicesUsage)
		return 0
	case "pair":
		return runDevicesPair(args[1:], stdout, stderr)
	case "ls", "revoke":
	default:
		fmt.Fprintf(stderr, "error: unknown devices command %q\nhelp: run `lucy devices --help`\n", args[0])
		return 2
	}
	fs := flag.NewFlagSet("devices "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args[1:], devicesUsage, "lucy devices --help", stdout, stderr); !ok {
		return code
	}
	if args[0] == "ls" && fs.NArg() != 0 || args[0] == "revoke" && fs.NArg() != 1 {
		fmt.Fprintf(stderr, "error: lucy devices %s takes %s\nhelp: run `lucy devices --help`\n", args[0],
			map[string]string{"ls": "no arguments", "revoke": "one device id"}[args[0]])
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	if args[0] == "revoke" {
		var res api.DeviceRevokeResult
		if err := c.Call(ctx, api.MethodDevRevoke, api.DeviceRevokeParams{ID: fs.Arg(0)}, &res); err != nil {
			return callFailed(err, c, stderr)
		}
		if res.Already {
			fmt.Fprintf(stdout, "revoked: %s (already)\n", res.ID)
		} else {
			fmt.Fprintf(stdout, "revoked: %s\n", res.ID)
		}
		return 0
	}
	var list api.DeviceList
	if err := c.Call(ctx, api.MethodDevices, api.NoParams{}, &list); err != nil {
		return callFailed(err, c, stderr)
	}
	if len(list.Devices) == 0 {
		fmt.Fprint(stdout, "devices[0]: none paired\n")
		return 0
	}
	fmt.Fprintf(stdout, "devices[%d]{id,name,scopes,revoked,paired_at,last_used}:\n", len(list.Devices))
	for _, d := range list.Devices {
		scopes := make([]string, len(d.Scopes))
		for i, s := range d.Scopes {
			scopes[i] = string(s)
		}
		used := "never"
		if !d.LastUsed.IsZero() {
			used = d.LastUsed.Format(time.RFC3339)
		}
		fmt.Fprintf(stdout, "  %s,%s,%s,%t,%s,%s\n", d.ID, csv(untrusted(d.Name)), csv(strings.Join(scopes, " ")), d.Revoked,
			d.PairedAt.Format(time.RFC3339), used)
	}
	return 0
}
