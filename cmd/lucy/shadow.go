package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/shadow"
)

const shadowUsage = `Usage:
  lucy shadow import [--socket <path>] <file>
  lucy shadow ls [--socket <path>] [--org <org>]
  lucy shadow replay [--socket <path>] [--org <org>] [--retry-failed]
  lucy shadow report [--socket <path>] [--org <org>] [--tasks]

Shadow mode compares lucy's decisions with the existing supervisor's on the same tasks, per task
class, before lucy takes a class over (LUCY-RUN-012). lucy learns what the existing supervisor did
only from a file you give it: it fetches nothing and reads no live state.

  import   reads <file>, a versioned JSON Lines record of the existing supervisor's tasks and their
           actions (docs/tech/shadow.md), and records each task. The whole file is checked first and
           refused, naming the line, if any line is refused (an unknown field, a value out of
           bounds, anything that looks like a credential); then nothing is imported. The daemon
           then records the tasks one by one, and refuses a task of an org with no admitted
           Airspace or a task id imported before with other contents: the import stops there, and
           the tasks recorded before it stay recorded. A task imported before is unchanged, so
           importing the fixed file again records only what is new.
           Each recorded task is then replayed (below) and its verdict counted; a task not
           replayed is listed with its reason: one recorded as failed is retried only by
           replay --retry-failed, any other by replay.
  ls       lists the imported tasks by org, class and task.
  replay   replays each imported task that no replay by this lucy covers. A replay flies the task
           through lucy's Tower in simulation only (a fake forge, Pilot and clock; no network):
           the Pilot asks the recorded questions and opens the recorded pull request, and lucy's
           decisions are compared with the existing supervisor's at each question and at the end.
           It replays in batches until none remain. A task whose replay fails is recorded as
           failed and skipped, so it never holds up the rest; the command names it and exits 1,
           and the task stays not comparable, its class blocked, until its record or this lucy's
           replay engine changes or --retry-failed tries it again. If the command stops on an
           error, the tasks already replayed are kept, and running it again with the same
           flags continues.
  report   shows each task class: its tasks by verdict and the class's verdict, the worst of its
           tasks'. matching: lucy decided as the existing supervisor did. stricter: lucy left to
           you what it did on its own. different: lucy ended otherwise, without doing more on its
           own. looser: lucy would have done on its own what it did not. A looser task, one not
           replayed, or one whose replay failed (not comparable) blocks takeover of its class.
           --tasks also shows each task's points, or why its replay failed.
`

func runShadow(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, "error: lucy shadow needs import or ls\nhelp: run `lucy shadow --help`\n")
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, shadowUsage)
		return 0
	case "import", "ls", "replay", "report":
	default:
		fmt.Fprintf(stderr, "error: unknown shadow command %q\nhelp: run `lucy shadow --help`\n", args[0])
		return 2
	}
	fs := flag.NewFlagSet("shadow "+args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	org := fs.String("org", "", "")
	withTasks := fs.Bool("tasks", false, "")
	retryFailed := fs.Bool("retry-failed", false, "")
	if code, ok := parseFlagsAllowingArgs(fs, args[1:], shadowUsage, "lucy shadow --help", stdout, stderr); !ok {
		return code
	}
	if args[0] == "import" && (fs.NArg() != 1 || *org != "") || args[0] != "import" && fs.NArg() != 0 || *withTasks && args[0] != "report" || *retryFailed && args[0] != "replay" {
		fmt.Fprintf(stderr, "error: lucy shadow %s takes %s\nhelp: run `lucy shadow --help`\n", args[0],
			map[string]string{"import": "one file", "ls": "no arguments", "replay": "no arguments", "report": "no arguments"}[args[0]])
		return 2
	}
	var tasks []shadow.Task
	if args[0] == "import" {
		f, err := os.Open(fs.Arg(0)) // #nosec G703 -- the export file the owner named on the command line; only read and parsed
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		tasks, err = shadow.Parse(f)
		_ = f.Close() // read-only
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\nhelp: nothing was imported; fix the file (docs/tech/shadow.md) and import it again\n", err)
			return 1
		}
	}
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	if args[0] == "replay" || args[0] == "report" {
		return shadowReplayOrReport(c, args[0], *org, *withTasks, *retryFailed, stdout, stderr)
	}
	if args[0] == "ls" {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		defer cancel()
		list, err := c.ShadowList(ctx, *org)
		if err != nil {
			return callFailed(err, c, stderr)
		}
		if len(list.Tasks) == 0 {
			fmt.Fprint(stdout, "tasks[0]: none\n")
			return 0
		}
		fmt.Fprintf(stdout, "tasks[%d]{org,class,task,posture,actions}:\n", len(list.Tasks))
		for _, t := range list.Tasks {
			fmt.Fprintf(stdout, "  %s,%s,%s,%s,%d\n", csv(t.Org), csv(t.Class), csv(t.Task), csv(t.Posture), t.Actions)
		}
		return 0
	}
	counts, verdicts := map[string]int{}, map[string]int{}
	var unreplayed []api.ShadowImported
	for i, t := range tasks {
		p := api.ShadowTask{Org: t.Org, Task: t.ID, Class: t.Class, Goal: t.Goal, Repository: t.Repository, Posture: t.Posture}
		for _, a := range t.Actions {
			p.Actions = append(p.Actions, api.ShadowAction{At: a.At, Action: a.Action, Text: a.Text, By: a.By, Checks: a.Checks})
		}
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		res, err := c.ShadowImport(ctx, p)
		cancel()
		if err != nil {
			fmt.Fprintf(stdout, "imported: %d\nunchanged: %d\nstopped_at: task %s (%d of %d)\n", counts["recorded"], counts["unchanged"], csv(t.ID), i+1, len(tasks))
			printUnreplayed(unreplayed, stdout, stderr)
			code := callFailed(err, c, stderr)
			fmt.Fprintf(stderr, "help: the %d tasks before it stay recorded; fix the file and import it again, which leaves them unchanged\n", i)
			return code
		}
		counts[res.Outcome]++
		if res.Verdict != "" {
			verdicts[res.Verdict]++
		}
		if res.ReplayError != "" {
			unreplayed = append(unreplayed, res)
		}
	}
	fmt.Fprintf(stdout, "imported: %d\nunchanged: %d\n", counts["recorded"], counts["unchanged"])
	fmt.Fprintf(stdout, "verdicts: matching %d, stricter %d, different %d, looser %d\n",
		verdicts["matching"], verdicts["stricter"], verdicts["different"], verdicts["looser"])
	printUnreplayed(unreplayed, stdout, stderr)
	fmt.Fprint(stdout, "help: run `lucy shadow report` to compare each task class\n")
	return 0
}

// printUnreplayed lists the imported tasks whose replay did not succeed, each with its reason, and
// says how to replay them: a task recorded as failed only with --retry-failed, the others plainly.
func printUnreplayed(tasks []api.ShadowImported, stdout, stderr io.Writer) {
	if len(tasks) == 0 {
		return
	}
	failed := 0
	fmt.Fprintf(stdout, "not_replayed[%d]{org,task,recorded_as_failed,reason}:\n", len(tasks))
	for _, t := range tasks {
		if t.ReplayFailed {
			failed++
		}
		fmt.Fprintf(stdout, "  %s,%s,%t,%s\n", csv(t.Org), csv(t.Task), t.ReplayFailed, csv(t.ReplayError))
	}
	fmt.Fprintf(stderr, "warning: %d tasks are recorded but not replayed\n", len(tasks))
	if failed > 0 {
		fmt.Fprint(stderr, "help: a task recorded as failed is skipped, and its class stays blocked; `lucy shadow replay --retry-failed` tries it again\n")
	}
	if failed < len(tasks) {
		fmt.Fprint(stderr, "help: run `lucy shadow replay` to replay the tasks not recorded as failed\n")
	}
}

func shadowReplayOrReport(c *client.Client, cmd, org string, withTasks, retryFailed bool, stdout, stderr io.Writer) int {
	if cmd == "replay" {
		return shadowReplay(c, org, retryFailed, stdout, stderr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*client.DefaultTimeout)
	defer cancel()
	rep, err := c.ShadowReport(ctx, org)
	if err != nil {
		return callFailed(err, c, stderr)
	}
	writeShadowReport(stdout, rep, withTasks)
	return 0
}

// shadowReplay calls shadow.replay until no task needs a replay. With retryFailed it retries the
// failures recorded before it started, once each: one that fails again is recorded after that
// point, so the loop ends.
func shadowReplay(c *client.Client, org string, retryFailed bool, stdout, stderr io.Writer) int {
	p := api.ShadowReplayParams{Org: org}
	if retryFailed {
		ctx, cancel := context.WithTimeout(context.Background(), client.DefaultTimeout)
		st, err := c.Status(ctx)
		cancel()
		if err != nil {
			return callFailed(err, c, stderr)
		}
		p.RetryFailedBefore = st.EventHead + 1
	}
	total := 0
	var failed []api.ShadowFailure
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*client.DefaultTimeout)
		res, err := c.ShadowReplay(ctx, p)
		cancel()
		if err != nil {
			code := callFailed(err, c, stderr)
			again := "lucy shadow replay"
			if retryFailed {
				// Plain replay skips the failures not yet retried; only --retry-failed continues.
				again += " --retry-failed"
			}
			fmt.Fprintf(stderr, "replayed_before_the_error: %d\nhelp: the tasks already replayed are kept; run `%s` again to continue\n", total, again)
			return code
		}
		total += res.Replayed
		failed = append(failed, res.Failed...)
		if res.Remaining == 0 {
			break
		}
	}
	fmt.Fprintf(stdout, "replayed: %d\n", total)
	if len(failed) == 0 {
		return 0
	}
	fmt.Fprintf(stdout, "failed[%d]{org,task,reason}:\n", len(failed))
	for _, f := range failed {
		fmt.Fprintf(stdout, "  %s,%s,%s\n", csv(f.Org), csv(f.Task), csv(f.Reason))
	}
	fmt.Fprint(stderr, "error: some tasks could not be replayed\nhelp: they are recorded as failed and skipped, and their classes stay blocked; `lucy shadow replay --retry-failed` tries them again\n")
	return 1
}

// writeShadowReport prints shadow mode's comparison, with each task's points when withTasks.
func writeShadowReport(stdout io.Writer, rep api.ShadowReport, withTasks bool) {
	if len(rep.Classes) == 0 {
		fmt.Fprint(stdout, "classes[0]: none\nhelp: import the existing supervisor's tasks with `lucy shadow import <file>`\n")
		return
	}
	fmt.Fprintf(stdout, "classes[%d]{org,class,tasks,matching,stricter,different,looser,not_replayed,failed,verdict,takeover_blocked}:\n", len(rep.Classes))
	for _, k := range rep.Classes {
		fmt.Fprintf(stdout, "  %s,%s,%d,%d,%d,%d,%d,%d,%d,%s,%t\n", csv(k.Org), csv(k.Class), k.Tasks, k.Matching, k.Stricter, k.Different,
			k.Looser, k.NotReplayed, k.Failed, csv(k.Verdict), k.Blocked)
	}
	if !withTasks {
		return
	}
	n := 0
	for _, t := range rep.Tasks {
		n += max(len(t.Points), 1)
	}
	fmt.Fprintf(stdout, "points[%d]{org,class,task,task_verdict,point,old,lucy,verdict}:\n", n)
	for _, t := range rep.Tasks {
		if t.Failed != "" {
			fmt.Fprintf(stdout, "  %s,%s,%s,not comparable: replay failed,,,%s,\n", csv(t.Org), csv(t.Class), csv(t.Task), csv(t.Failed))
			continue
		}
		if len(t.Points) == 0 {
			fmt.Fprintf(stdout, "  %s,%s,%s,not replayed,,,,\n", csv(t.Org), csv(t.Class), csv(t.Task))
			continue
		}
		for _, p := range t.Points {
			point := p.Kind
			if p.Kind == "question" {
				point = fmt.Sprintf("question %d", p.Index)
			}
			fmt.Fprintf(stdout, "  %s,%s,%s,%s,%s,%s,%s,%s\n", csv(t.Org), csv(t.Class), csv(t.Task), csv(t.Verdict), csv(point),
				csv(p.Old), csv(p.Lucy), csv(p.Verdict))
		}
	}
	return
}
