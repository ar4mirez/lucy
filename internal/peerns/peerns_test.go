package peerns

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func listen(t *testing.T) (net.Listener, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "pns") // short: a Unix socket's path is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) }) // a temp dir this test made
	sock := filepath.Join(dir, "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, sock
}

// A peer in the listener's namespace is admitted; one in another is closed and reported. Here the
// peer is this process, so its namespace is the test's own: the oracle is /proc/self/ns/mnt.
func TestAListenerAdmitsOnlyItsNamespace(t *testing.T) {
	if !Supported {
		l, sock := listen(t)
		go func() {
			if c, err := net.Dial("unix", sock); err == nil {
				defer c.Close()
				time.Sleep(time.Second)
			}
		}()
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err := MountNS(c); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("MountNS here: %v, want ErrUnsupported", err)
		}
		return
	}
	self, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Self(); err != nil || got != self {
		t.Fatalf("Self: %q, %v, want %q", got, err, self)
	}
	for _, c := range []struct {
		ns    string
		admit bool
	}{{self, true}, {"mnt:[1]", false}, {"", false}} {
		l, sock := listen(t)
		refused := make(chan error, 4)
		pl := &Listener{Listener: l, NS: c.ns, OnRefuse: func(err error) { refused <- err }}
		got := make(chan net.Conn, 1)
		go func() {
			conn, err := pl.Accept()
			if err == nil {
				got <- conn
			}
		}()
		conn, err := net.Dial("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case a := <-got:
			_ = a.Close()
			if !c.admit {
				t.Errorf("a peer was admitted to namespace %q", c.ns)
			}
		case <-time.After(500 * time.Millisecond):
			if c.admit {
				t.Errorf("the peer in namespace %q was not admitted", c.ns)
			}
			b := make([]byte, 1)
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			if _, err := conn.Read(b); err == nil {
				t.Errorf("a refused peer's connection was not closed")
			}
			select {
			case err := <-refused:
				if err == nil {
					t.Error("a refusal with no reason")
				}
			case <-time.After(time.Second):
				t.Error("the refusal was not reported")
			}
		}
		_ = conn.Close()
		_ = l.Close()
	}
}
