//go:build unix

// Package pilotio relays a Pilot's standard streams between the runner on the host and the
// Pilot's program in its org's container (D16). berth's supervised processes take no stdin, so the
// Pilot's process is a lucy shim (`lucy pilot-io`) that dials the run's I/O socket, mounted into
// the container, proves its placement first, and only then starts the Pilot's program and relays
// its stdin, stdout and stderr, its exit and a stop.
//
// The protocol is frames on one stream connection: a kind byte, a 4-byte big-endian length and at
// most MaxFrame bytes of payload. The shim sends Hello (its placement token) and waits. The host
// verifies the token and answers Ready, or Refused with why and closes. Ready's payload, when the
// host has one, is a JSON object of the run's variables (RunEnvNames), which the shim adds to its
// program's environment. Nothing else is sent before Ready, and the shim starts no program before
// it. Then the host sends Stdin, StdinClosed and Stop,
// and the shim sends Stdout, Stderr, LeaderExited once the program's leader exits (its 4-byte exit
// code; output may follow) and, last, Exit (a 4-byte exit code). Before Exit, a shim that retains
// its run's checkout sends Checkout (its CheckoutState as JSON) and waits for CheckoutVerdict.
//
// The host's listener serves one session: the first connection that proves its placement. A
// connection that does not is refused, and once a session holds, the socket is closed and removed,
// so no other connection can reach the run.
package pilotio

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ar4mirez/lucy/internal/peerns"
)

// RunEnvFlag is `lucy pilot-io`'s flag saying its runner sends the run's variables with Ready. A
// lucy that would drop them does not have it, and refuses to run.
const RunEnvFlag = "--run-env"

// RetainCheckoutFlag keeps a bounded Pilot's checkout for handoff recovery.
const RetainCheckoutFlag = "--retain-checkout"

// RetainedCheckoutSuffix distinguishes retained checkouts from those an ordinary sweep removes.
const RetainedCheckoutSuffix = "-checkpoint"

// RunEnvNames are the variables a run's host may hand its shim with Ready: the run's identity and
// free text. They are not among the variables berth starts the process with, because berth
// classifies those and, for an org with mediated credentials, refuses a value that looks like a
// credential, which a long flight name or a goal naming "$VAR/path" can. This way they also reach
// only a process whose placement is proven.
var RunEnvNames = []string{"LUCY_RUN", "LUCY_RUN_ORG", "LUCY_RUN_PROJECT", "LUCY_RUN_FLIGHT",
	"LUCY_RUN_GENERATION", "LUCY_RUN_GOAL", "LUCY_RUN_BASE"}

// withRunEnv is env with the variables of Ready's payload set; one that is not the run's refuses
// the lot.
func withRunEnv(env []string, payload []byte) ([]string, error) {
	if len(payload) == 0 {
		return env, nil
	}
	var run map[string]string
	if err := json.Unmarshal(payload, &run); err != nil {
		return nil, fmt.Errorf("pilotio: the runner's run variables: %w", err)
	}
	env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		_, ok := run[name]
		return ok
	})
	for _, name := range slices.Sorted(maps.Keys(run)) {
		if !slices.Contains(RunEnvNames, name) {
			return nil, fmt.Errorf("pilotio: the runner sent the variable %q, which is not the run's", name)
		}
		env = append(env, name+"="+run[name])
	}
	return env, nil
}

// Frame kinds.
const (
	kindHello       byte = 1  // shim to host: its placement token
	kindReady       byte = 2  // host to shim: the token verified; start the program
	kindRefused     byte = 3  // host to shim: why the token did not verify
	kindStdin       byte = 4  // host to shim
	kindStdinClosed byte = 5  // host to shim
	kindStop        byte = 6  // host to shim: stop the program
	kindStdout      byte = 7  // shim to host
	kindStderr      byte = 8  // shim to host
	kindExit        byte = 9  // shim to host: its exit code, then the shim closes
	kindLeaderExit  byte = 10 // shim to host: the program's leader exited with this code; output may follow
	kindCheckout    byte = 12 // shim to host: its output ended; the state of the checkout it retains
	kindVerdict     byte = 13 // host to shim: one byte, 1 to remove the retained checkout
	kindAlive       byte = 11 // shim to host: its program has exited and it is still reading or removing the run's checkout
)

// aliveEvery is how often a shim removing its run's checkout says so, so the session's exit idle
// bound, which is for output an escaped descendant holds, does not end the session meanwhile.
const aliveEvery = time.Second

// MaxFrame bounds one frame's payload.
const MaxFrame = 1 << 20

// HelloTimeout is how long either side waits for the handshake.
const HelloTimeout = 30 * time.Second

// ExitIdle is how long, once the program's leader has exited, a session waits for the shim's next
// frame before it ends the session itself; Listener.ExitIdle overrides it.
const ExitIdle = 30 * time.Second

// ErrExitIdle is a session the host ended because, after the program's leader exited, the shim
// sent nothing for the exit idle bound: an escaped descendant still held the program's output.
var ErrExitIdle = errors.New("pilotio: the session went idle after the program exited")

// stopGrace is how long a stop waits, after SIGTERM, for the program to exit and its output to
// reach the host before the shim kills the group and hangs up.
const stopGrace = 5 * time.Second

// ErrRefused is the host refusing the shim's placement.
var ErrRefused = errors.New("pilotio: the runner refused this process's placement")

// writeFrame writes one frame. The write that completes it is the last: a peer may act on a whole
// frame and hang up at once, and a write after it, even of no bytes, would then fail a frame that
// was delivered.
func writeFrame(w io.Writer, kind byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("pilotio: a frame of %d bytes is over %d", len(payload), MaxFrame)
	}
	var h [5]byte
	h[0] = kind
	binary.BigEndian.PutUint32(h[1:], uint32(len(payload))) // #nosec G115 -- at most MaxFrame, checked above
	if _, err := w.Write(h[:]); err != nil || len(payload) == 0 {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > MaxFrame {
		return 0, nil, fmt.Errorf("pilotio: a frame of %d bytes is over %d", n, MaxFrame)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, nil, err
	}
	return h[0], p, nil
}

// conn serializes frame writes on one connection.
type conn struct {
	c  net.Conn
	r  *bufio.Reader
	mu sync.Mutex
}

func (c *conn) send(kind byte, p []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return writeFrame(c.c, kind, p)
}

// streamWriter sends what is written to it as frames of kind, in chunks of at most MaxFrame.
type streamWriter struct {
	c    *conn
	kind byte
}

func (w streamWriter) Write(p []byte) (int, error) {
	for off := 0; off < len(p); off += MaxFrame {
		end := min(off+MaxFrame, len(p))
		if err := w.c.send(w.kind, p[off:end]); err != nil {
			return off, err
		}
	}
	return len(p), nil
}

// RunShim is the container's side: it sends token over c, waits for the host's answer, and only
// on Ready starts argv, with env and the run's variables Ready carried, relaying its streams over
// c until it exits; it returns the program's exit code. After placement it reserves checkout, when given, and cleans it before reporting exit. A
// refusal starts nothing and returns ErrRefused. When the host goes away or sends Stop, the
// program's process group is killed.
func RunShim(ctx context.Context, c net.Conn, token string, argv []string, env []string, checkout *Checkout) (int, error) {
	if len(argv) == 0 || argv[0] == "" {
		return 0, errors.New("pilotio: no program to run")
	}
	cn := &conn{c: c, r: bufio.NewReader(c)}
	defer c.Close()
	stopHello := context.AfterFunc(ctx, func() { _ = c.Close() })
	if err := cn.send(kindHello, []byte(token)); err != nil {
		stopHello()
		return 0, cmp.Or(ctx.Err(), err)
	}
	_ = c.SetReadDeadline(time.Now().Add(HelloTimeout))
	kind, p, err := readFrame(cn.r)
	stopHello()
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("pilotio: no answer to the placement: %w", err)
	}
	_ = c.SetReadDeadline(time.Time{})
	switch kind {
	case kindReady:
		if err := ctx.Err(); err != nil {
			return 0, err
		}
	case kindRefused:
		return 0, fmt.Errorf("%w: %s", ErrRefused, p)
	default:
		return 0, fmt.Errorf("pilotio: the runner answered the placement with frame %d", kind)
	}
	report := func(message string) {
		if cn.send(kindStderr, []byte(message)) != nil {
			_, _ = fmt.Fprint(os.Stderr, message)
		}
	}
	var cleanup func() error
	env, err = withRunEnv(env, p)
	if err == nil && checkout != nil {
		cleanup, err = checkout.reserve(env, report)
	}
	if err != nil {
		report("lucy pilot-io: " + err.Error() + "\n")
		return 1, sendExit(cn, kindExit, 1)
	}
	verdict := make(chan bool, 1)
	code, err := runProgram(ctx, cn, argv, env, checkout != nil, verdict)
	if checkout != nil && checkout.Retain && (err != nil || !removeRetained(cn, checkout.Dir, env, verdict)) {
		cleanup = nil
	}
	if cleanup != nil {
		if kept := cleanWhileAlive(cn, aliveEvery, cleanup); kept != nil {
			report(fmt.Sprintf("lucy pilot-io: the Pilot checkout is kept: %v\n", kept))
		}
	}
	if err != nil {
		return code, err
	}
	return code, sendExit(cn, kindExit, code)
}

// removeRetained tells the host what the checkout at dir holds and reports whether it said to
// remove it. A checkout whose state could not be read, and one whose host is gone, is kept.
func removeRetained(cn *conn, dir string, env []string, verdict <-chan bool) bool {
	remove := false
	_ = cleanWhileAlive(cn, aliveEvery, func() error {
		st := readCheckout(dir, env)
		b, err := json.Marshal(st)
		if err == nil {
			err = cn.send(kindCheckout, b)
		}
		if err == nil {
			remove = <-verdict && st.Err == ""
		}
		return err
	})
	return remove
}

// cleanWhileAlive runs cleanup, sending kindAlive every interval until it returns. A send that
// fails or waits on a host that stopped reading only ends the reminders, never the cleanup.
func cleanWhileAlive(cn *conn, every time.Duration, cleanup func() error) error {
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if cn.send(kindAlive, nil) != nil {
					return
				}
			}
		}
	}()
	return cleanup()
}

func sendExit(cn *conn, kind byte, code int) error {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(code))) // #nosec G115 -- an exit code, sent as its int32 bits
	return cn.send(kind, b[:])
}

// runProgram runs argv until it exits and its output ended. verdict, once argv has started, is given
// the host's word on a retained checkout, and closed when the host is gone.
func runProgram(ctx context.Context, cn *conn, argv, env []string, managedCheckout bool, verdict chan<- bool) (int, error) {
	c := cn.c
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the Pilot's program, as the runner named it to berth
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	or, ow, err := os.Pipe()
	if err != nil {
		return 0, err
	}
	defer or.Close()
	er, ew, err := os.Pipe()
	if err != nil {
		_ = ow.Close()
		return 0, err
	}
	defer er.Close()
	cmd.Stdout, cmd.Stderr = ow, ew
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	_, _ = ow.Close(), ew.Close()
	if err != nil {
		return 0, err
	}
	done := make(chan struct{})
	defer close(done)
	var groupMu sync.Mutex
	reaped := false
	signal := func(sig syscall.Signal) {
		groupMu.Lock()
		defer groupMu.Unlock()
		if !reaped {
			_ = syscall.Kill(-cmd.Process.Pid, sig)
		}
	}
	var abortOnce sync.Once
	abort := func() { // the host is gone or will not take the output: end everything
		abortOnce.Do(func() {
			signal(syscall.SIGKILL)
			_, _, _ = c.Close(), or.Close(), er.Close()
		})
	}
	defer context.AfterFunc(ctx, abort)()
	in := &inbox{}
	in.cond = sync.NewCond(&in.mu)
	defer in.discard()
	go func() { // the host's stdin, off the frame reader so a program not reading it holds up nothing
		defer stdin.Close()
		for {
			p, ok := in.pop()
			if !ok {
				return
			}
			if _, err := stdin.Write(p); err != nil {
				in.discard()
				return
			}
		}
	}()
	var stopOnce sync.Once
	go func() { // the host's frames: stdin, its end, a stop; the host gone ends the program
		defer close(verdict)
		for {
			kind, p, err := readFrame(cn.r)
			if err != nil {
				abort()
				return
			}
			switch kind {
			case kindStdin:
				in.push(p)
			case kindStdinClosed:
				in.close()
			case kindVerdict:
				select {
				case verdict <- len(p) == 1 && p[0] == 1:
				default:
				}
			case kindStop:
				signal(syscall.SIGTERM)
				stopOnce.Do(func() {
					go func() {
						select {
						case <-time.After(stopGrace):
							if managedCheckout {
								// Keep the session for cleanup unless the runner stopped taking output.
								_ = c.SetWriteDeadline(time.Now().Add(time.Second))
								signal(syscall.SIGKILL)
							} else {
								abort()
							}
						case <-done:
						}
					}()
				})
			}
		}
	}()
	var relay sync.WaitGroup
	for _, s := range []struct {
		f    *os.File
		kind byte
	}{{or, kindStdout}, {er, kindStderr}} {
		relay.Go(func() {
			if _, err := io.Copy(streamWriter{cn, s.kind}, s.f); err != nil {
				abort()
			}
		})
	}
	err = cmd.Wait()
	signal(syscall.SIGKILL) // what the program left behind in its group
	groupMu.Lock()
	reaped = true
	groupMu.Unlock()
	code := 0
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		code = ee.ExitCode()
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
	default:
		return 0, err
	}
	_ = sendExit(cn, kindLeaderExit, code)
	relay.Wait()
	if managedCheckout {
		_ = c.SetWriteDeadline(time.Time{})
	}
	return code, nil
}

// inbox queues the host's stdin for the program, so the frame reader never waits on the program.
type inbox struct {
	mu   sync.Mutex
	cond *sync.Cond
	q    [][]byte
	end  bool
}

func (b *inbox) push(p []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.end {
		b.q = append(b.q, p)
		b.cond.Signal()
	}
}

// close ends the program's stdin once what is queued is written.
func (b *inbox) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.end = true
	b.cond.Signal()
}

// discard drops what is queued and ends the program's stdin.
func (b *inbox) discard() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.q, b.end = nil, true
	b.cond.Signal()
}

func (b *inbox) pop() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for len(b.q) == 0 && !b.end {
		b.cond.Wait()
	}
	if len(b.q) == 0 {
		return nil, false
	}
	p := b.q[0]
	b.q[0], b.q = nil, b.q[1:]
	return p, true
}

// Listener is the host's side of one run's I/O socket.
type Listener struct {
	path string
	l    net.Listener
	// ExitIdle, when set, replaces the package's ExitIdle for the sessions Accept returns.
	ExitIdle time.Duration
	// RunEnv is what Ready carries to the shim that proves its placement: variables named in
	// RunEnvNames. Set it before Accept.
	RunEnv map[string]string
}

// Listen makes the run's I/O socket at path, 0600: its directory, mounted into the org's
// container, is what lets the shim reach it.
func Listen(path string) (*Listener, error) {
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = l.Close()
		return nil, err
	}
	return &Listener{path: path, l: l}, nil
}

// Close closes the socket and removes it. Its path is the listener's own socket.
func (l *Listener) Close() error {
	err := l.l.Close()
	if rerr := os.Remove(l.path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		err = errors.Join(err, rerr)
	}
	return err
}

// Accept waits, until ctx ends, for the first connection whose placement token verify accepts,
// answers it Ready and returns its session. Each connection's handshake runs on its own: one that
// sends no Hello within HelloTimeout, or whose token does not verify, is refused with why and closed,
// and Accept waits on. Once it returns a session, the socket is closed and removed, and every other
// connection is refused or closed: nothing else reaches the run. verify may run for several
// connections at once.
func (l *Listener) Accept(ctx context.Context, verify func(token string) error) (*Session, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = l.l.Close() })
	defer stop()
	h := &handshakes{won: make(chan *conn, 1)}
	if len(l.RunEnv) > 0 {
		b, err := json.Marshal(l.RunEnv)
		if err != nil {
			return nil, err
		}
		h.ready = b
	}
	failed := make(chan error, 1)
	go func() {
		for {
			c, err := l.l.Accept()
			if err != nil {
				failed <- err
				return
			}
			go h.run(ctx, c, verify)
		}
	}()
	select {
	case cn := <-h.won:
		cancel()
		_ = l.Close() // one session: nothing else connects to this run
		return newSession(cn, cmp.Or(l.ExitIdle, ExitIdle)), nil
	case err := <-failed:
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		h.end()
		return nil, err
	case <-ctx.Done():
		h.end()
		return nil, ctx.Err()
	}
}

// handshakes lets the first connection that verifies hold the session, and no other.
type handshakes struct {
	mu    sync.Mutex
	held  bool
	won   chan *conn
	ready []byte // Ready's payload
}

// end holds the session for no one, closing a connection that won while Accept gave up.
func (h *handshakes) end() {
	h.mu.Lock()
	h.held = true
	h.mu.Unlock()
	select {
	case cn := <-h.won:
		_ = cn.c.Close()
	default:
	}
}

func (h *handshakes) run(ctx context.Context, c net.Conn, verify func(token string) error) {
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	cn := &conn{c: c, r: bufio.NewReader(c)}
	_ = c.SetReadDeadline(time.Now().Add(HelloTimeout))
	kind, p, err := readFrame(cn.r)
	_ = c.SetReadDeadline(time.Time{})
	if err == nil && kind != kindHello {
		err = errors.New("the first frame is not a hello")
	}
	if err == nil {
		err = verify(string(p))
	}
	if err == nil {
		if h.claim(cn, stop) {
			return
		}
		err = errors.New("the run already has its session")
	}
	_ = cn.send(kindRefused, []byte(err.Error()))
	stop()
	_ = c.Close()
}

// claim answers cn Ready and hands it to Accept, unless another connection holds the session or
// Accept has given up.
func (h *handshakes) claim(cn *conn, stop func() bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held || !stop() || cn.send(kindReady, h.ready) != nil {
		return false
	}
	h.held = true
	h.won <- cn
	return true
}

// Session is the host's end of a running Pilot's streams.
type Session struct {
	c              *conn
	stdout, stderr *io.PipeReader
	ow, ew         *io.PipeWriter
	done           chan struct{}
	code           int
	err            error
	idle           time.Duration
	leader         chan struct{}
	leaderCode     int
	checkout       chan CheckoutState
}

func newSession(c *conn, idle time.Duration) *Session {
	or, ow := io.Pipe()
	er, ew := io.Pipe()
	s := &Session{c: c, stdout: or, stderr: er, ow: ow, ew: ew, done: make(chan struct{}), idle: idle,
		leader: make(chan struct{}), checkout: make(chan CheckoutState, 1)}
	go s.read()
	return s
}

func (s *Session) read() {
	defer close(s.done)
	defer close(s.checkout)
	defer func() { _ = s.c.c.Close() }()
	exited := false
	for {
		if exited {
			_ = s.c.c.SetReadDeadline(time.Now().Add(s.idle))
		}
		kind, p, err := readFrame(s.c.r)
		if exited && errors.Is(err, os.ErrDeadlineExceeded) {
			_ = s.c.c.SetWriteDeadline(time.Now().Add(time.Second))
			_ = s.c.send(kindStop, nil)
			s.code = s.leaderCode
			s.err = fmt.Errorf("%w: nothing for %v after its leader exited with %d", ErrExitIdle, s.idle, s.leaderCode)
			s.ow.CloseWithError(s.err)
			s.ew.CloseWithError(s.err)
			return
		}
		if err != nil {
			s.err = fmt.Errorf("pilotio: the Pilot's shim went away: %w", err)
			s.ow.CloseWithError(s.err)
			s.ew.CloseWithError(s.err)
			return
		}
		switch kind {
		case kindStdout:
			_, _ = s.ow.Write(p)
		case kindStderr:
			_, _ = s.ew.Write(p)
		case kindAlive: // the shim is busy with its checkout; reading it renewed the idle bound
		case kindCheckout:
			var st CheckoutState
			if err := json.Unmarshal(p, &st); err != nil {
				st = CheckoutState{Err: "the shim's report of it is not valid"}
			}
			select {
			case s.checkout <- st:
			default:
			}
			_ = s.ow.Close()
		case kindLeaderExit:
			if !exited && len(p) == 4 {
				s.leaderCode = int(int32(binary.BigEndian.Uint32(p))) // #nosec G115 -- the shim's int32 exit code, sent as its bits
				exited = true
				close(s.leader)
			}
		case kindExit:
			if len(p) == 4 {
				s.code = int(int32(binary.BigEndian.Uint32(p))) // #nosec G115 -- the shim's int32 exit code, sent as its bits
			}
			_ = s.ow.Close()
			_ = s.ew.Close()
			return
		}
	}
}

// PeerMountNS is the mount namespace of the shim on the far end of the session (peerns.MountNS):
// the namespace of the org's container it proved its placement in.
func (s *Session) PeerMountNS() (string, error) { return peerns.MountNS(s.c.c) }

// Stdout is the program's standard output; it ends at its exit, before the end of Stderr when the
// shim retains a checkout. Stdout and Stderr share one
// connection, so drain both at the same time: an undrained one holds back the other and Wait.
func (s *Session) Stdout() io.Reader { return s.stdout }

// Stderr is the program's standard error; it ends at its exit. Drain it with Stdout.
func (s *Session) Stderr() io.Reader { return s.stderr }

// Stdin is the program's standard input; closing it closes the program's.
func (s *Session) Stdin() io.WriteCloser { return stdinWriter{s.c} }

type stdinWriter struct{ c *conn }

func (w stdinWriter) Write(p []byte) (int, error) { return streamWriter{w.c, kindStdin}.Write(p) }
func (w stdinWriter) Close() error                { return w.c.send(kindStdinClosed, nil) }

// Stop asks the shim to stop the program: SIGTERM to its process group, and if it has not exited
// and its output reached the host within stopGrace, the shim kills the group and hangs up. Stop
// does not wait for the request to be sent, so it never waits behind a Stdin write.
func (s *Session) Stop() { go func() { _ = s.c.send(kindStop, nil) }() }

// Checkout waits, once Stdout has ended, for the state of the checkout the shim retains. ok is
// false when the session ended without one. The shim then waits for SettleCheckout.
func (s *Session) Checkout() (st CheckoutState, ok bool) {
	st, ok = <-s.checkout
	return st, ok
}

// SettleCheckout tells the shim to remove the checkout it retains, or to keep it.
func (s *Session) SettleCheckout(remove bool) error {
	verdict := []byte{0}
	if remove {
		verdict[0] = 1
	}
	return s.c.send(kindVerdict, verdict)
}

// LeaderExited is closed once the program's leader has exited; its output may still follow.
func (s *Session) LeaderExited() <-chan struct{} { return s.leader }

// LeaderCode is the leader's exit code, and whether it has exited yet.
func (s *Session) LeaderCode() (int, bool) {
	select {
	case <-s.leader:
		return s.leaderCode, true
	default:
		return 0, false
	}
}

// Wait waits for the program's exit and returns its code, or why the shim went away first. When a
// descendant that left the program's process group still holds its output after the leader
// exited, and the shim sends nothing for the exit idle bound, the session stops the program and
// hangs up itself: Wait returns the leader's code and ErrExitIdle.
func (s *Session) Wait() (int, error) {
	<-s.done
	return s.code, s.err
}

// errClosed is what Stdout and Stderr return once the session is closed.
var errClosed = errors.New("pilotio: the session is closed")

// Close drops the connection, so the shim kills the program, and ends Stdout and Stderr, so Wait
// returns even when they were not drained.
func (s *Session) Close() error {
	err := s.c.c.Close()
	_ = s.stdout.CloseWithError(errClosed)
	_ = s.stderr.CloseWithError(errClosed)
	return err
}
