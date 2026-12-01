package daemon

import (
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/remote"
)

// The oracle is the remote transport as decided: off until the owner names its addresses, which
// must be loopback or tailnet; 0.0.0.0, a LAN address or a hostname refuses the daemon's start.
func TestOpenRemote(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	if lns, info, err := openRemote(Options{}, log); err != nil || lns != nil || info != nil {
		t.Fatalf("off by default: %v %v %v", lns, info, err)
	}
	dir := filepath.Join(t.TempDir(), "remote")
	for _, bad := range []string{"0.0.0.0:7443", "192.168.1.2:7443", "localhost:7443", "127.0.0.1:0"} {
		if _, _, err := openRemote(Options{RemoteListen: []string{bad}, RemoteDir: dir}, log); !errors.Is(err, remote.ErrBind) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	lns, info, err := openRemote(Options{RemoteListen: []string{"127.0.0.1:47443"}, RemoteDir: dir}, log)
	if err != nil {
		t.Skipf("the test port is taken: %v", err)
	}
	defer func() {
		for _, l := range lns {
			_ = l.Close()
		}
	}()
	if len(lns) != 1 || info == nil || len(info.Listen) != 1 || !strings.HasPrefix(info.Listen[0], "127.0.0.1:") || !strings.HasPrefix(info.Fingerprint, "sha256:") {
		t.Fatalf("on: %v %+v", lns, info)
	}
}
