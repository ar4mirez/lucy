package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const flightUsage = `Usage:
  lucy flight new --org <org> --runway <runway> [--name <name>] [--goal <text>] [--acceptance <text>]
                  [--class <class>] [--closes <n>[,<n>...]] [--autonomy owner|green|client]
                  [--delivery pull-request|report] [--shape ship|research] [--from-issue <n>]
                  [--dry-run] [--socket <path>]

new writes a Flight resource into the daemon's config directory, as
<org>/flights/<name>.yaml, and reloads the config: no hand-written YAML. The daemon builds the
YAML from the flags and checks the directory with the new file in it as lucy config validate does.
It writes the file only when nothing in the directory is refused, the Flight is Ready, and its
name is free: no other Flight, in any org, has it, the Tower flies or flew no flight of that name,
and no file is at its path. Otherwise it writes nothing, lists why and exits 1. The write is
recorded as config.flight_created under your name, and the reload follows it at once.

  --org         the airspace (org): the Flight's namespace
  --runway      the Runway, in the org, the result is delivered to
  --name        the Flight's name; by default issue-<n>, from --from-issue, or from --closes when
                it names one issue
  --goal        what it is for, up to 4096 characters
  --acceptance  its acceptance test, up to 4096 characters
  --class       its task class: a lower-case letter or digit, then up to 31 lower-case letters,
                digits or '-'
  --closes      the issues its pull request closes; repeat it or give a comma-separated list
  --autonomy    owner, green or client. By default the Runway's posture applies: the file states
                none of its own. It may only tighten the Runway's posture, never loosen it; a
                Runway that sets no posture needs one here.
  --delivery    pull-request (the default) or report: the one the shape needs
  --shape       ship (the default) or research; research delivers a report
  --from-issue  an issue of the Runway's repository, read through the org's forge: its title and
                body (without its acceptance section) fill --goal, the text under its first
                heading that starts with Acceptance fills --acceptance, and the issue fills
                --closes, each only when not given. Issue text is the forge's, untrusted, and
                becomes the Pilot's goal: read it with --dry-run first.
  --dry-run     print the YAML on stdout and write nothing; problems go to stderr (exit 1)

Exits 0 when the Flight is written and the reload applied, or a dry run found nothing wrong; 1 when
it was refused (nothing written) or the reload that followed did not apply; 2 on a usage error.

Requires decide scope, as lucy answer, lucy approve and lucy cancel do.
`

func runFlight(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "error: missing subcommand\nhelp: run `lucy flight --help`\n")
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, flightUsage)
		return 0
	case "new":
		return runFlightNew(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown flight subcommand %q\nhelp: run `lucy flight --help`\n", args[0])
		return 2
	}
}

// closesFlag declares --closes: repeatable, each a comma-separated list of issue numbers.
func closesFlag(fs *flag.FlagSet) *[]int {
	var closes []int
	fs.Func("closes", "", func(v string) error {
		for part := range strings.SplitSeq(v, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "#")))
			if err != nil || n < 1 {
				return errors.New("an issue number is a positive integer")
			}
			closes = append(closes, n)
		}
		return nil
	})
	return &closes
}

func runFlightNew(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("flight new", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	var p api.FlightNewParams
	fs.StringVar(&p.Org, "org", "", "")
	fs.StringVar(&p.Name, "name", "", "")
	fs.StringVar(&p.Runway, "runway", "", "")
	fs.StringVar(&p.Class, "class", "", "")
	fs.StringVar(&p.Goal, "goal", "", "")
	fs.StringVar(&p.Acceptance, "acceptance", "", "")
	fs.StringVar(&p.Autonomy, "autonomy", "", "")
	fs.StringVar(&p.Delivery, "delivery", "", "")
	fs.StringVar(&p.Shape, "shape", "", "")
	fs.IntVar(&p.FromIssue, "from-issue", 0, "")
	fs.BoolVar(&p.DryRun, "dry-run", false, "")
	closes := closesFlag(fs)
	if code, ok := parseFlags(fs, args, flightUsage, "lucy flight --help", stdout, stderr); !ok {
		return code
	}
	if p.FromIssue < 0 {
		fmt.Fprint(stderr, "error: --from-issue takes an issue number\nhelp: run `lucy flight --help`\n")
		return 2
	}
	p.Closes = *closes
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*client.DefaultTimeout)
	defer cancel()
	var res api.FlightNewResult
	if err := c.Call(ctx, api.MethodFlightNew, p, &res); err != nil {
		return callFailed(err, c, stderr)
	}
	return writeFlightNew(stdout, stderr, res)
}

// writeFlightNew prints what flights.new did, and returns the exit code: 1 when it refused. A dry
// run prints the YAML alone on stdout, so it can be saved as a file, and its notes on stderr. The
// YAML may hold forge text: every line is escaped, which leaves printable text as it is.
func writeFlightNew(stdout, stderr io.Writer, res api.FlightNewResult) int {
	notes := stdout
	if res.DryRun {
		notes = stderr
		if res.YAML != "" {
			for _, line := range strings.Split(strings.TrimSuffix(res.YAML, "\n"), "\n") {
				fmt.Fprintln(stdout, escaped(line))
			}
		}
	}
	name := res.Org + "/" + res.Flight
	if res.Flight == "" {
		name = res.Org + "/-"
	}
	fmt.Fprintf(notes, "flight: %s\n", untrusted(name))
	if res.File != "" {
		fmt.Fprintf(notes, "file: %s\n", untrusted(res.File))
	}
	if res.Posture != "" {
		owner := "its own"
		if res.Inherits {
			owner = "its Runway's"
		}
		fmt.Fprintf(notes, "posture: %s (%s)\n", res.Posture, owner)
	}
	if len(res.Refused) > 0 {
		fmt.Fprintf(notes, "refused[%d]:\n", len(res.Refused))
		for _, why := range res.Refused {
			fmt.Fprintf(notes, "  %s\n", escaped(why))
		}
		fmt.Fprint(notes, "written: no; nothing was written\nhelp: fix what is listed, then run `lucy flight new` again\n")
		return 1
	}
	if res.DryRun {
		fmt.Fprint(notes, "written: no (dry run)\n")
		return 0
	}
	fmt.Fprintf(notes, "written: yes\nby: %s\n", untrusted(res.By))
	if r := res.Reload; r != nil {
		switch {
		case r.Applied:
			fmt.Fprintf(notes, "reload: applied\n")
		case r.Failed != "":
			fmt.Fprintf(notes, "reload: failed: %s\nhelp: run `lucy config status`\n", untrusted(r.Failed))
			return 1
		default:
			fmt.Fprintf(notes, "reload: refused (%d resources); the daemon keeps its last good config\nhelp: run `lucy config validate`, fix them, then `lucy config reload`\n", len(r.Refused))
			return 1
		}
	}
	fmt.Fprintf(notes, "help: run `lucy flights` to see it\n")
	return 0
}
