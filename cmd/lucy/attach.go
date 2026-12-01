package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const attachUsage = `Usage:
  lucy attach [--socket <path>] [--after <seq>] [--no-input] <org>/<run>

Shows a run's live session (LUCY-VIEW-001): what its Pilot streams (output, activity, questions)
and what lucy records about the run, as it happens, in any terminal. The session belongs to lucy,
not to the viewer: Ctrl-C (or closing the terminal) detaches and the session keeps
running; attach again at any time. Everything the run streams is untrusted and printed escaped, one
line per event.

When the run asks a question, a line typed and ended with Enter answers it, as ` + "`lucy answer`" + `
would: the owner's answer, recorded with its digest only. Nothing else typed is sent. --no-input
only watches. lucy attach ends when the run ends.

  --after <seq>   start after this event (lucy events --run lists them); 0 shows the run from its start
`

// attachWait is how long one attach.read waits for a new event.
const attachWait = 10 * time.Second

func runAttach(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return attach(ctx, args, os.Stdin, stdout, stderr)
}

// attach follows a run's session until it ends, ctx ends (a detach), or input ends.
func attach(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	after := fs.Int64("after", 0, "")
	noInput := fs.Bool("no-input", false, "")
	if code, ok := parseFlagsAllowingArgs(fs, args, attachUsage, "lucy attach --help", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 || *after < 0 || !strings.Contains(fs.Arg(0), "/") {
		fmt.Fprint(stderr, "error: lucy attach takes one run, as <org>/<run>, for example acme/f1#2\nhelp: run `lucy attach --help`; `lucy status` lists the runs\n")
		return 2
	}
	run := fs.Arg(0)
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	lines := make(chan string)
	var inputDone chan struct{}
	if !*noInput {
		inputDone = make(chan struct{})
		go func(done chan struct{}) {
			defer close(done)
			sc := bufio.NewScanner(stdin)
			sc.Buffer(make([]byte, 0, 4096), 4096)
			for sc.Scan() {
				select {
				case lines <- sc.Text():
				case <-ctx.Done():
					return
				}
			}
		}(inputDone)
	}
	reads := make(chan readResult, 1)
	read := func(seq int64) {
		go func() {
			rctx, cancel := context.WithTimeout(ctx, attachWait+client.DefaultTimeout)
			defer cancel()
			var page api.AttachPage
			err := c.Call(rctx, api.MethodAttach, api.AttachParams{Run: run, AfterSeq: seq, WaitMS: int(attachWait / time.Millisecond)}, &page)
			reads <- readResult{page, err}
		}()
	}
	var cur api.AttachPage
	first, asked := true, ""
	read(*after)
	for {
		select {
		case <-ctx.Done():
			fmt.Fprintf(stdout, "detached: %s keeps running; `lucy attach %s` attaches again\n", run, run)
			return 0
		case <-inputDone:
			inputDone = nil // input ended: keep watching; only a detach or the run's end stops this
			fmt.Fprint(stdout, "input ended: watching only\n")
		case line := <-lines:
			if answerLine(ctx, c, cur, line, stdout, stderr) {
				cur.Asking = false
			}
		case r := <-reads:
			if r.err != nil {
				if ctx.Err() != nil {
					continue // detaching: the select above says so
				}
				return callFailed(r.err, c, stderr)
			}
			cur = r.page
			if first {
				fmt.Fprintf(stdout, "attached: %s (flight %s, %s); Ctrl-C detaches, the session keeps running\n", run, csv(cur.Flight), cur.State)
				first = false
			}
			for _, e := range cur.Events {
				fmt.Fprintf(stdout, "%s %s: %s\n", e.Time.Local().Format("15:04:05"), e.Kind, untrusted(e.Text))
			}
			if cur.Asking && cur.Question != asked {
				asked = cur.Question
				fmt.Fprintf(stdout, "asking: %s\n", untrusted(cur.Question))
				if !*noInput {
					fmt.Fprint(stdout, "answer: type it and press Enter\n")
				}
			}
			if cur.Final {
				fmt.Fprintf(stdout, "ended: %s", cur.State)
				if cur.Reason != "" {
					fmt.Fprintf(stdout, ": %s", untrusted(cur.Reason))
				}
				fmt.Fprintln(stdout)
				return 0
			}
			read(cur.Next)
		}
	}
}

type readResult struct {
	page api.AttachPage
	err  error
}

// answerLine sends a typed line as the answer to the run's open question, and nothing when the run
// is not asking. It reports whether the answer was taken.
func answerLine(ctx context.Context, c *client.Client, cur api.AttachPage, line string, stdout, stderr io.Writer) bool {
	line = strings.TrimSpace(line)
	switch {
	case line == "":
		return false
	case !cur.Asking:
		fmt.Fprint(stdout, "not sent: the run is not asking\n")
		return false
	}
	actx, cancel := context.WithTimeout(ctx, client.DefaultTimeout)
	defer cancel()
	res, err := c.Answer(actx, api.AnswerParams{Flight: cur.Flight, Answer: line})
	if err != nil {
		var e *api.Error
		if errors.As(err, &e) {
			fmt.Fprintf(stderr, "error: not answered: %s\n", e.Message)
			return false
		}
		fmt.Fprintf(stderr, "error: not answered: %v\n", err)
		return false
	}
	fmt.Fprintf(stdout, "answered: %s (%s)\n", res.Flight, res.State)
	return true
}
