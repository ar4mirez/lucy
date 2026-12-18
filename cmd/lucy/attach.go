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

	"golang.org/x/sys/unix"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
)

const attachUsage = `Usage:
  lucy attach [--socket <path>] [--input | --quit-keys] <org>/<run>
  lucy attach [--socket <path>] [--input | --quit-keys] <org>/<flight>

Shows a run's live session (LUCY-VIEW-001): what its Pilot streams (output, activity, questions)
and what lucy records about the run, as it happens, in any terminal. The session belongs to lucy,
not to the viewer: Ctrl-C (or closing the terminal) detaches and the session keeps
running; attach again at any time. Everything the run streams is untrusted and printed escaped, one
line per event, from the run's first event. lucy attach ends when the run ends.

A run is <flight>#<n>, as lucy flights shows the newest; <flight>@<n> names the same run and needs
no quoting in a shell. With a flight alone, lucy attaches to its live run, or its latest when none
is live. A run that does not exist is refused with the flight's runs and what its next run waits on.

It only watches and reads no input, unless --input is given. With --input, when the run asks a
question, a line typed and ended with Enter answers it, as ` + "`lucy answer`" + ` would: the owner's
answer, recorded with its digest only, at most 4096 bytes. Nothing else typed is sent.

  --input       answer the run's open question with a typed line
  --quit-keys   q or Esc detach too, as lucy tui's hand-off asks; nothing typed is sent
`

// attachWait is how long one attach.read waits for a new event.
const attachWait = 10 * time.Second

// maxAnswer is the longest answer questions.answer takes, in bytes.
const maxAnswer = 4096

// inputLine is one line typed into lucy attach --input, or word that one was too long to send.
type inputLine struct {
	text    string
	tooLong bool
}

func runAttach(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return attach(ctx, args, os.Stdin, stdout, stderr)
}

// attach follows a run's session until it ends or ctx ends (a detach).
func attach(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sock := fs.String("socket", "", "")
	input := fs.Bool("input", false, "")
	quitKeys := fs.Bool("quit-keys", false, "")
	if code, ok := parseFlagsAllowingArgs(fs, args, attachUsage, "lucy attach --help", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() != 1 || !strings.Contains(fs.Arg(0), "/") {
		fmt.Fprint(stderr, "error: lucy attach takes one run or flight, as <org>/<run> or <org>/<flight>, for example acme/f1#2, acme/f1@2 or acme/f1\nhelp: run `lucy attach --help`; `lucy flights` lists each flight's latest run\n")
		return 2
	}
	if *input && *quitKeys {
		fmt.Fprint(stderr, "error: --input and --quit-keys both read the keyboard; use one\nhelp: run `lucy attach --help`\n")
		return 2
	}
	run := fs.Arg(0)
	c, code := dial(*sock, stderr)
	if c == nil {
		return code
	}
	defer c.Close()
	detachKeys := "Ctrl-C"
	if *quitKeys {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		restore, err := keyMode(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		defer restore()
		go readQuitKeys(stdin, cancel)
		detachKeys = "q, Esc or Ctrl-C"
	}
	lines := make(chan inputLine)
	var inputDone chan struct{}
	if *input {
		inputDone = make(chan struct{})
		go readLines(ctx, stdin, lines, inputDone)
	}
	reads := make(chan readResult, 1)
	read := func(seq int64) {
		target := run // read now: run is replaced, in the loop below, by the run the daemon resolved
		go func() {
			rctx, cancel := context.WithTimeout(ctx, attachWait+client.DefaultTimeout)
			defer cancel()
			var page api.AttachPage
			err := c.Call(rctx, api.MethodAttach, api.AttachParams{Run: target, AfterSeq: seq, WaitMS: int(attachWait / time.Millisecond)}, &page)
			reads <- readResult{page, err}
		}()
	}
	var cur api.AttachPage
	first, asked := true, ""
	read(0)
	for {
		select {
		case <-ctx.Done():
			fmt.Fprintf(stdout, "detached: %s keeps running; `lucy attach %s` attaches again\n", run, run)
			return 0
		case <-inputDone:
			inputDone = nil // input ended: keep watching; only a detach or the run's end stops this
			fmt.Fprint(stdout, "input ended: watching only\n")
		case line := <-lines:
			if line.tooLong {
				fmt.Fprintf(stdout, "not sent: an answer is at most %d bytes\n", maxAnswer)
				continue
			}
			if answerLine(ctx, c, cur, line.text, stdout, stderr) {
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
			if cur.Run != "" {
				run = cur.Run // a flight named alone is now the run it stood for, kept for every later read
			}
			if first {
				fmt.Fprintf(stdout, "attached: %s (flight %s, %s); %s detaches, the session keeps running\n", run, csv(cur.Flight), cur.State, detachKeys)
				first = false
			}
			for _, e := range cur.Events {
				fmt.Fprintf(stdout, "%s %s: %s\n", e.Time.Local().Format("15:04:05"), e.Kind, untrusted(e.Text))
			}
			if !cur.Asking {
				asked = ""
			} else if cur.Question != asked {
				asked = cur.Question
				fmt.Fprintf(stdout, "asking: %s\n", untrusted(cur.Question))
				if *input {
					fmt.Fprint(stdout, "answer: type it and press Enter\n")
				} else {
					fmt.Fprint(stdout, "answer with `lucy answer <flight> <answer>`, or attach with --input\n")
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

// keyMode puts a terminal stdin in the mode that hands over each key as it is pressed, unechoed,
// with Ctrl-C still an interrupt, and returns what puts it back. Other stdin is left as it is.
func keyMode(stdin io.Reader) (func(), error) {
	f, ok := stdin.(*os.File)
	if !ok {
		return func() {}, nil
	}
	fd := int(f.Fd())
	old, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return func() {}, nil // not a terminal
	}
	keys := *old
	keys.Lflag &^= unix.ECHO | unix.ICANON
	keys.Lflag |= unix.ISIG
	keys.Cc[unix.VMIN], keys.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &keys); err != nil {
		return nil, fmt.Errorf("the terminal: %w", err)
	}
	return func() { _ = unix.IoctlSetTermios(fd, ioctlSetTermios, old) }, nil // best effort
}

// readQuitKeys calls quit when q or Esc is pressed. Keys such as the arrows also begin with Esc,
// but arrive with the rest of their sequence in the same read.
func readQuitKeys(stdin io.Reader, quit func()) {
	b := make([]byte, 16)
	for {
		n, err := stdin.Read(b)
		if n > 0 && (b[0] == 'q' || (n == 1 && b[0] == 0x1b)) {
			quit()
			return
		}
		if err != nil {
			return
		}
	}
}

// readLines sends each line read from stdin until it ends, and closes done. A line longer than an
// answer may be is thrown away and sent as too long, and reading goes on.
func readLines(ctx context.Context, stdin io.Reader, lines chan<- inputLine, done chan<- struct{}) {
	defer close(done)
	br := bufio.NewReaderSize(stdin, maxAnswer+1)
	for {
		b, err := br.ReadSlice('\n')
		l := inputLine{text: string(b)}
		if errors.Is(err, bufio.ErrBufferFull) {
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			l = inputLine{tooLong: true}
		}
		if l.tooLong || len(b) > 0 {
			select {
			case lines <- l:
			case <-ctx.Done():
				return
			}
		}
		if err != nil {
			return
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
