package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/config"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
	"github.com/ar4mirez/lucy/internal/review"
	"github.com/ar4mirez/lucy/internal/runner"
)

const statusUsage = `Usage:
  lucy status [--socket <path>]

Shows the running daemon's version, API version, uptime and event log head, through the
daemon's API, the configured resource policy and its recent decisions, and how lucy refers
to you (the [you] section of config.toml). Once a pull request with a Pilot run has merged, it also
shows the average Pilot tokens per merged pull request by Runway, class and setting, cache tokens
included, over the pull requests whose usage is known. Exits 1 when no
daemon is running, 2 when config.toml is invalid.
`

const eventsUsage = `Usage:
  lucy events [--run <org>/<run>] [--after <seq>] [--limit <n>] [--socket <path>]

Lists events from the daemon's log with a sequence number greater than --after (default 0),
oldest first, at most --limit (default 100, at most 500). With --run, only that run's events, for
example lucy events --run 'example-org/example-flight#2'. Each event shows its kind and text
(a failing check stage and the end of its output, a note, the agent's output), escaped as untrusted.
`

func runStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlags(fs, args, statusUsage, "lucy status --help", stdout, stderr); !ok {
		return code
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	w, err := c.Hello(ctx)
	if err != nil {
		return callFailed(err, c, stderr)
	}
	st, err := c.Status(ctx)
	if err != nil {
		return callFailed(err, c, stderr)
	}
	var you string
	if remoteTarget == "" {
		cfg, err := config.LoadDefault()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\nhelp: fix config.toml, or remove it to use the defaults\n", err)
			return 2
		}
		you = cfg.You.Label()
	}
	fmt.Fprintf(stdout, "daemon: running\nversion: %s\nclient_version: %s\napi_version: %d\npid: %d\n",
		st.ServerVersion, version, w.APIVersion, st.PID)
	fmt.Fprintf(stdout, "started_at: %s\nuptime: %s\nevent_head: %d\nrefused_connections: %d\n",
		st.StartedAt.Format(time.RFC3339), time.Duration(st.UptimeSeconds)*time.Second, st.EventHead, st.RefusedConnections)
	if remoteTarget != "" {
		fmt.Fprintf(stdout, "remote: %s (%s)\ncaller: %s\n", remoteTarget, c.Socket(), w.Caller.Actor)
	} else {
		fmt.Fprintf(stdout, "socket: %s\ncaller: %s\nyou: %s\n", c.Socket(), w.Caller.Actor, you)
		if st.Remote.Fingerprint == "" {
			fmt.Fprint(stdout, "remote: off\n")
		} else {
			fmt.Fprintf(stdout, "remote: %s\n", strings.Join(st.Remote.Listen, ", "))
		}
	}
	if st.Remote.Fingerprint != "" {
		fmt.Fprintf(stdout, "remote_fingerprint: %s\nremote_cert_expires: %s\n", st.Remote.Fingerprint, st.Remote.NotAfter.Format(time.RFC3339))
	}
	if len(st.Supervisors) > 0 {
		fmt.Fprintf(stdout, "supervisors[%d]{org,armed,day,tokens,daily_tokens,route}:\n", len(st.Supervisors))
		for _, s := range st.Supervisors {
			fmt.Fprintf(stdout, "  %s,%t,%s,%d,%d,%s\n", csv(s.Org), s.Armed, s.Day, s.Tokens, s.DailyTokens, csv(s.Route))
		}
	}
	writeResources(stdout, st.Resources)
	writeRoutingUsage(stdout, st.RoutingUsage)
	writeNoRunner(ctx, c, stdout)
	return 0
}

// writeNoRunner says plainly which orgs have a queued run and no runner to take it: the flights
// wait on the owner, and nothing grounds them. It prints nothing when every org is served, or when
// the daemon cannot list its flights.
func writeNoRunner(ctx context.Context, c *client.Client, stdout io.Writer) {
	var list api.FlightList
	if err := c.Call(ctx, api.MethodFlights, api.NoParams{}, &list); err != nil {
		return
	}
	var lines []string
	for _, f := range list.Flights {
		if f.Waiting != "" && !strings.HasPrefix(f.Waiting, "resource policy") {
			lines = append(lines, fmt.Sprintf("  %s/%s: %s\n", untrusted(f.Org), untrusted(f.Name), untrusted(f.Waiting)))
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(stdout, "no_runner[%d]: no runner is connected for the org of each flight below; its run stays queued\n", len(lines))
	for _, l := range lines {
		fmt.Fprint(stdout, l)
	}
}

func runEvents(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	after := fs.Int64("after", 0, "")
	limit := fs.Int("limit", 0, "")
	run := fs.String("run", "", "")
	if code, ok := parseFlags(fs, args, eventsUsage, "lucy events --help", stdout, stderr); !ok {
		return code
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	page, err := c.Events(ctx, api.EventsParams{AfterSeq: *after, Limit: *limit, Run: *run})
	if err != nil {
		return callFailed(err, c, stderr)
	}
	writeEvents(stdout, page, *after, *run)
	return 0
}

// writeEvents prints a page of events. With a run, each row also has what the event reported:
// the kind and text of a run.event, the text untrusted (agent and tool output), so the owner reads
// a failing check stage's output where the Tower's question points.
func writeEvents(stdout io.Writer, page api.EventsPage, after int64, run string) {
	if len(page.Events) == 0 {
		fmt.Fprintf(stdout, "events[0]: none after seq %d (head %d)\n", after, page.Head)
		return
	}
	detailed := run != ""
	for _, e := range page.Events {
		detailed = detailed || e.Type == (resourcepolicy.Decision{}).EventType()
	}
	if !detailed {
		fmt.Fprintf(stdout, "events[%d]{seq,stream,stream_version,type,type_version,time,actor}:\n", len(page.Events))
	} else {
		fmt.Fprintf(stdout, "events[%d]{seq,stream,stream_version,type,type_version,time,actor,kind,text}:\n", len(page.Events))
	}
	for _, e := range page.Events {
		row := fmt.Sprintf("  %d,%s,%d,%s,%d,%s,%s", e.Seq, csv(e.Stream), e.StreamVersion, e.Type,
			e.TypeVersion, e.Time.Format(time.RFC3339Nano), csv(e.Actor))
		if detailed {
			kind, text := runEventSummary(e)
			row += "," + untrusted(kind) + "," + untrusted(text)
		}
		fmt.Fprintln(stdout, row)
	}
	if page.More {
		if run != "" {
			fmt.Fprintf(stdout, "more: run `lucy events --run %s --after %d`\n", run, page.Next)
		} else {
			fmt.Fprintf(stdout, "more: run `lucy events --after %d`\n", page.Next)
		}
	}
}

// runEventSummary is the kind and text a run's event shows in lucy events --run: a streamed event's
// own; for the event that ends the run, its outcome as the kind and, as the text, the need, the
// reason (an exit status, a failed check) and the pull request it reported, so a run that ended
// says why; and for the others that end or replace one, the fact. Empty for the rest. Reason and
// text are untrusted: the caller escapes them.
func runEventSummary(e api.EventInfo) (kind, text string) {
	switch e.Type {
	case (resourcepolicy.Decision{}).EventType():
		var d resourcepolicy.Decision
		if json.Unmarshal(e.Payload, &d) != nil {
			return "", ""
		}
		text := d.Summary()
		if d.Usage != nil {
			text += ", daily " + resourceWindow(d.Usage.Daily) + ", weekly " + resourceWindow(d.Usage.Weekly)
		}
		if c := d.Capacity; c != nil {
			text += fmt.Sprintf(", leases machine %d/%d, org %d/%d, project %d/%d", c.MachineLeased, c.MachineConcurrency,
				c.OrgLeased, c.OrgConcurrency, c.ProjectLeased, c.ProjectConcurrency)
		}
		return d.Reason, text
	case "review.completed":
		var p review.Completed
		if json.Unmarshal(e.Payload, &p) != nil {
			return "", ""
		}
		text := fmt.Sprintf("%d blockers", p.Blockers)
		if p.Error != "" {
			text = "failed: " + p.Error
		}
		if p.ReusedFrom != 0 {
			text += fmt.Sprintf(" (reused review at seq %d)", p.ReusedFrom)
		}
		return string(cmp.Or(p.Mode, review.Full)), text
	case "run.routing_escalated":
		var p runner.RoutingEscalation
		if json.Unmarshal(e.Payload, &p) == nil {
			return p.Reason, "retry at " + p.To.String()
		}
	case "routing.regressed":
		var p resourcepolicy.RoutingRegression
		if json.Unmarshal(e.Payload, &p) == nil {
			return p.Reason, fmt.Sprintf("proof %d invalidated", p.ProofSeq)
		}
	case "run.event":
		var p struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(e.Payload, &p) // a payload that does not decode shows no kind or text
		return p.Kind, p.Text
	case "run.finished":
		var p struct {
			Outcome string `json:"outcome"`
			Handoff string `json:"handoff"`
			Need    string `json:"need"`
			Reason  string `json:"reason"`
			PR      int    `json:"pr"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		var parts []string
		if p.Need != "" {
			parts = append(parts, "need "+p.Need)
		}
		if p.Reason != "" {
			parts = append(parts, p.Reason)
		}
		if p.PR > 0 {
			parts = append(parts, fmt.Sprintf("PR #%d", p.PR))
		}
		if p.Handoff != "" {
			parts = append(parts, p.Handoff)
		}
		return p.Outcome, strings.Join(parts, ": ")
	case "run.expired":
		return "lost", "the lease expired: no runner renewed it"
	case "run.replaced":
		var p struct {
			By string `json:"by"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		return "lost", "replaced by " + p.By
	}
	return "", ""
}

// csv quotes a value that would break the row: a comma, quote or newline.
func csv(s string) string {
	if !strings.ContainsAny(s, ",\"\n\r") {
		return s
	}
	return `"` + strings.NewReplacer(`"`, `""`, "\n", `\n`, "\r", `\r`).Replace(s) + `"`
}

// untrusted makes text the daemon marks untrusted safe to print as one row field: escaped, then
// quoted by csv.
func untrusted(s string) string {
	return csv(escaped(s))
}

// escaped makes untrusted text safe to print: a backslash becomes \\ and every rune
// unicode.IsPrint rejects (controls such as ESC, tabs, newlines, bidi overrides and other format
// characters) becomes a \uXXXX or \UXXXXXXXX escape, so the terminal shows the text as recorded
// and cannot be steered by it.
func escaped(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r > 0xFFFF:
			fmt.Fprintf(&b, `\U%08X`, r)
		default:
			fmt.Fprintf(&b, `\u%04X`, r)
		}
	}
	return b.String()
}
