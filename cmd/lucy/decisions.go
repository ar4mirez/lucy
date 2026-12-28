package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/decision"
	"github.com/ar4mirez/lucy/internal/tower"
)

const decisionsUsage = `Usage:
  lucy decisions [--socket <path>] [--all] [--json]
  lucy decisions ack [--socket <path>] <id>

Lists the decisions that wait on you, oldest first: a Pilot's question (settle it with lucy
answer), a merge that holds for your approval (lucy approve), a merge no approval clears because
its head has no lucy proof, shown as waiting on lucy (lucy refresh), and an operation on an org's
container that holds until you confirm the sessions it stops (lucy sandbox confirm). Each is
projected from the event log; only your recorded word closes one, nothing expires it and no agent
can answer it. --all lists the answered, superseded and archived ones too. --json prints each as
the spec's Decision resource (ai-sdlc.io/v1alpha1, RFC-0035), one JSON object per line.

A report that lucy reopened an issue, which a flight's merge closed though the flight did not name
it, waits for your acknowledgement: lucy decisions ack DEC-NNNN records your word on the flight
and closes the report; it changes nothing else.
`

const approveUsage = `Usage:
  lucy approve [--socket <path>] <flight>

Approves, as you, the merge a flight holds for. The Tower asks the policy engine again with your
approval, bound to the facts it holds now, so an approval lapses when the pull request's head or
base moves. lucy decisions lists the merges that wait on you.

A merge that holds only because lucy has no verified proof of its head is refused: no approval
clears it, and lucy refresh <flight> recovers it.
`

const refreshUsage = `Usage:
  lucy refresh [--full-review] [--socket <path>] <flight>

Recovers, as you, a flight's open pull request. One that is behind its base or conflicts with it
gets a new run of the flight that merges the base into the branch, resolves the conflicts and
pushes through lucy's push gate, so the new head is proved and signed. One that is up to date but
whose head has no verified lucy proof (someone pushed it outside lucy) gets a run that runs lucy
check and the review on that head and, when they pass, signs lucy's proof of it. No gate is
loosened. A holder flight's head is only proved; lucy updates its branch itself.

Use --full-review to run a fresh review of the whole pull request, including an up-to-date head.
`

func runDecisions(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "ack" {
		return runDecisionsAck(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("decisions", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	all := fs.Bool("all", false, "")
	asJSON := fs.Bool("json", false, "")
	if code, ok := parseFlags(fs, args, decisionsUsage, "lucy decisions --help", stdout, stderr); !ok {
		return code
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var list api.CatalogList
	if err := c.Call(ctx, api.MethodDecList, api.CatalogParams{All: *all}, &list); err != nil {
		return callFailed(err, c, stderr)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		for _, d := range list.Decisions {
			if err := enc.Encode(resourceOf(d)); err != nil {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 1
			}
		}
		return 0
	}
	writeDecisions(stdout, list)
	return 0
}

// resourceOf is a catalog decision in the spec's Decision shape.
func resourceOf(d api.CatalogDecision) decision.Resource {
	var seq int64
	_, _ = fmt.Sscanf(d.ID, "DEC-%d", &seq) // the id is the daemon's own, DEC-<seq>
	var sup int64
	if d.SupersededBy != "" {
		_, _ = fmt.Sscanf(d.SupersededBy, "DEC-%d", &sup)
	}
	return decision.Row{Seq: seq, Kind: d.Kind, Org: d.Org, Subject: d.Subject, Ref: d.Ref, Summary: d.Summary, Body: d.Body,
		Lifecycle: d.Lifecycle, AnsweredBy: d.AnsweredBy, AnsweredAt: d.AnsweredAt, SupersededBy: sup, Opened: d.Opened,
		Updated: d.Updated, Waiting: d.Waiting}.Resource()
}

func runApprove(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("approve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, approveUsage, "lucy approve --help", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, "error: lucy approve needs one flight\nhelp: run `lucy approve --help`; `lucy decisions` lists the merges that wait on you\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var res api.ApproveResult
	if err := c.Call(ctx, api.MethodApprove, api.ApproveParams{Flight: fs.Arg(0)}, &res); err != nil {
		return callFailed(err, c, stderr)
	}
	fmt.Fprintf(stdout, "approved: %s\nstate: %s\n", res.Flight, res.State)
	return 0
}

// runRefresh has lucy recover, as the owner, a flight's open pull request.
func runRefresh(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("refresh", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	fullReview := fs.Bool("full-review", false, "")
	if code, ok := parseFlagsAllowingArgs(fs, args, refreshUsage, "lucy refresh --help", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, "error: lucy refresh needs one flight\nhelp: run `lucy refresh --help`; `lucy flights` lists them\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var res api.RefreshResult
	if err := c.Call(ctx, api.MethodRefresh, api.RefreshParams{Flight: fs.Arg(0), FullReview: *fullReview}, &res); err != nil {
		return callFailed(err, c, stderr)
	}
	what := "a run that merges the base into the pull request's branch is due"
	if res.Action == tower.ReproveStarted {
		what = "a run that checks, reviews and proves the pull request's head started"
	}
	fmt.Fprintf(stdout, "refresh: %s\nstate: %s\naction: %s\n", res.Flight, res.State, what)
	if *fullReview {
		fmt.Fprintln(stdout, "review: fresh full review requested")
	}
	return 0
}

// runDecisionsAck acknowledges, as the owner, the report of an issue lucy reopened.
func runDecisionsAck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("decisions ack", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, decisionsUsage, "lucy decisions --help", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, "error: lucy decisions ack takes one decision id\nhelp: run `lucy decisions --help`\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var res api.AckResult
	if err := c.Call(ctx, api.MethodDecAck, api.AckParams{ID: fs.Arg(0)}, &res); err != nil {
		return callFailed(err, c, stderr)
	}
	fmt.Fprintf(stdout, "acknowledged: %s\nflight: %s\nissue: #%d\n", res.ID, untrusted(res.Flight), res.Issue)
	return 0
}

const mergeUsage = `Usage:
  lucy merge [--socket <path>] <flight>

Asks the Tower to decide a flight's merge now, on facts it reads afresh from the forge. It goes
through lucy's one merge function: every gate and rule applies as on any step (green checks, the
signed proof of the exact head, closing references, the posture and your approvals), so it never
merges what lucy would otherwise refuse; it only decides sooner. The forge merges only on the
Tower's order from a recorded cleared decision. It prints the decision and the flight's state.
`

func runMerge(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("merge", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	if code, ok := parseFlagsAllowingArgs(fs, args, mergeUsage, "lucy merge --help", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fmt.Fprint(stderr, "error: lucy merge needs one flight\nhelp: run `lucy merge --help`; `lucy flights` lists them\n")
		return 2
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
	defer cancel()
	var res api.MergeResult
	if err := c.Call(ctx, api.MethodMerge, api.MergeParams{Flight: fs.Arg(0)}, &res); err != nil {
		return callFailed(err, c, stderr)
	}
	fmt.Fprintf(stdout, "flight: %s\nstate: %s\ndecision: %s\nrule: %s\nreason: %s\n", res.Flight, res.State, res.Outcome, res.Rule, untrusted(res.Reason))
	return 0
}

// writeDecisions prints the decisions that wait on the owner, one row each.
func writeDecisions(stdout io.Writer, list api.CatalogList) {
	if len(list.Decisions) == 0 {
		fmt.Fprint(stdout, "decisions[0]: nothing waits on you\n")
		return
	}
	fmt.Fprintf(stdout, "decisions[%d]{id,lifecycle,scope,opened,summary,settle}:\n", len(list.Decisions))
	for _, d := range list.Decisions {
		settle := ""
		if len(d.Options) > 0 {
			settle = d.Options[0].Description
		}
		fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%s\n", d.ID, d.Lifecycle, untrusted(d.Scope), d.Opened.Format(time.RFC3339), untrusted(d.Summary), untrusted(settle))
		if d.Waiting != "" {
			fmt.Fprintf(stdout, "    waiting on lucy: %s\n", untrusted(d.Waiting))
		}
		if d.Body != "" {
			fmt.Fprintf(stdout, "    asks: %s\n", untrusted(d.Body))
		}
		if d.ProposedBy != "" {
			fmt.Fprintf(stdout, "    suggested by %s (proposal %s; accept it as `lucy questions` shows it): %s%s\n", untrusted(d.ProposedBy),
				untrusted(d.ProposalID), untrusted(d.Proposed), cutShort(d.ProposalTruncated))
		}
	}
}
