//go:build unix

// Package pilotio relays a Pilot's standard streams between the runner on the host and the
// Pilot's program in its org's container (D16). berth's supervised processes take no stdin, so the
// Pilot's process is a lucy shim (`lucy pilot-io`) that dials the run's I/O socket, mounted into
// the container, proves its placement first, and only then starts the Pilot's program and relays
// its stdin, stdout and stderr, its exit and a stop.
//
// The protocol is frames on one stream connection: a kind byte, a 4-byte big-endian length and at
// most MaxFrame bytes of payload. The shim sends Hello (its placement token) and waits. The host
// verifies the token and answers Ready, or Refused with why and closes. Nothing else is sent before
// Ready, and the shim starts no program before it. Then the host sends Stdin, StdinClosed and Stop,
// and the shim sends Stdout, Stderr and, last, Exit (a 4-byte exit code).
//
// The host's listener serves one session: the first connection that proves its placement. A
// connection that does not is refused, and once a session holds, the socket is closed and removed,
// so no other connection can reach the run.
package pilotio

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// Frame kinds.
const (
	kindHello       byte = 1 // shim to host: its placement token
	kindReady       byte = 2 // host to shim: the token verified; start the program
	kindRefused     byte = 3 // host to shim: why the token did not verify
	kindStdin       byte = 4 // host to shim
	kindStdinClosed byte = 5 // host to shim
	kindStop        byte = 6 // host to shim: stop the program
	kindStdout      byte = 7 // shim to host
	kindStderr      byte = 8 // shim to host
	kindExit        byte = 9 // shim to host: its exit code, then the shim closes
)

// MaxFrame bounds one frame's payload.
const MaxFrame = 1 << 20

// HelloTimeout is how long either side waits for the handshake.
const HelloTimeout = 30 * time.Second

// ErrRefused is the host refusing the shim's placement.
var ErrRefused = errors.New("pilotio: the runner refused this process's placement")

func writeFrame(w io.Writer, kind byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("pilotio: a frame of %d bytes is over %d", len(payload), MaxFrame)
	}
	var h [5]byte
	h[0] = kind
	binary.BigEndian.PutUint32(h[1:], uint32(len(payload)))
	if _, err := w.Write(h[:]); err != nil {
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
// on Ready starts argv, relaying its streams over c until it exits; it returns the program's exit
// code. A refusal starts nothing and returns ErrRefused. When the host goes away, or sends Stop,
// the program's process group is killed.
func RunShim(ctx context.Context, c net.Conn, token string, argv []string, env []string) (int, error) {
	if len(argv) == 0 || argv[0] == "" {
		return 0, errors.New("pilotio: no program to run")
	}
	cn := &conn{c: c, r: bufio.NewReader(c)}
	defer c.Close()
	if err := cn.send(kindHello, []byte(token)); err != nil {
		return 0, err
	}
	_ = c.SetReadDeadline(time.Now().Add(HelloTimeout))
	kind, p, err := readFrame(cn.r)
	if err != nil {
		return 0, fmt.Errorf("pilotio: no answer to the placement: %w", err)
	}
	_ = c.SetReadDeadline(time.Time{})
	switch kind {
	case kindReady:
	case kindRefused:
		return 0, fmt.Errorf("%w: %s", ErrRefused, p)
	default:
		return 0, fmt.Errorf("pilotio: the runner answered the placement with frame %d", kind)
	}
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- the Pilot's program, as the runner named it to berth
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = streamWriter{cn, kindStdout}, streamWriter{cn, kindStderr}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	kill := func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	stop := context.AfterFunc(ctx, kill)
	defer stop()
	go func() { // the host's frames: stdin, its end, a stop; the host gone kills the program
		for {
			kind, p, err := readFrame(cn.r)
			if err != nil {
				kill()
				return
			}
			switch kind {
			case kindStdin:
				if _, err := stdin.Write(p); err != nil {
					_ = stdin.Close()
				}
			case kindStdinClosed:
				_ = stdin.Close()
			case kindStop:
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			}
		}
	}()
	code := 0
	if err := cmd.Wait(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return 0, err
		}
		code = ee.ExitCode()
		if code < 0 {
			code = 128 + int(syscall.SIGKILL)
		}
	}
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(int32(code)))
	return code, cn.send(kindExit, b[:])
}

// Listener is the host's side of one run's I/O socket.
type Listener struct {
	path string
	l    net.Listener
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
// answers it Ready and returns its session. A connection that sends no Hello in time, or whose
// token does not verify, is refused with why and closed, and Accept waits on. Once it returns a
// session, the socket is closed and removed: nothing else can connect.
func (l *Listener) Accept(ctx context.Context, verify func(token string) error) (*Session, error) {
	stop := context.AfterFunc(ctx, func() { _ = l.l.Close() })
	defer stop()
	for {
		c, err := l.l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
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
		if err != nil {
			_ = cn.send(kindRefused, []byte(err.Error()))
			_ = c.Close()
			continue
		}
		if err := cn.send(kindReady, nil); err != nil {
			_ = c.Close()
			continue
		}
		_ = l.Close() // one session: nothing else connects to this run
		return newSession(cn), nil
	}
}

// Session is the host's end of a running Pilot's streams.
type Session struct {
	c              *conn
	stdout, stderr *io.PipeReader
	ow, ew         *io.PipeWriter
	done           chan struct{}
	code           int
	err            error
}

func newSession(c *conn) *Session {
	or, ow := io.Pipe()
	er, ew := io.Pipe()
	s := &Session{c: c, stdout: or, stderr: er, ow: ow, ew: ew, done: make(chan struct{})}
	go s.read()
	return s
}

func (s *Session) read() {
	defer close(s.done)
	defer func() { _ = s.c.c.Close() }()
	for {
		kind, p, err := readFrame(s.c.r)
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
		case kindExit:
			if len(p) == 4 {
				s.code = int(int32(binary.BigEndian.Uint32(p)))
			}
			_ = s.ow.Close()
			_ = s.ew.Close()
			return
		}
	}
}

// Stdout is the program's standard output; it ends at its exit.
func (s *Session) Stdout() io.Reader { return s.stdout }

// Stderr is the program's standard error; it ends at its exit.
func (s *Session) Stderr() io.Reader { return s.stderr }

// Stdin is the program's standard input; closing it closes the program's.
func (s *Session) Stdin() io.WriteCloser { return stdinWriter{s.c} }

type stdinWriter struct{ c *conn }

func (w stdinWriter) Write(p []byte) (int, error) { return streamWriter{w.c, kindStdin}.Write(p) }
func (w stdinWriter) Close() error                { return w.c.send(kindStdinClosed, nil) }

// Stop asks the shim to stop the program (SIGTERM to its process group).
func (s *Session) Stop() error { return s.c.send(kindStop, nil) }

// Wait waits for the program's exit and returns its code, or why the shim went away first.
func (s *Session) Wait() (int, error) {
	<-s.done
	return s.code, s.err
}

// Close drops the connection: the shim then kills the program.
func (s *Session) Close() error { return s.c.c.Close() }
