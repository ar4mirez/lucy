package daemon

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/api/client"
	"github.com/ar4mirez/lucy/internal/testenv"
)

const handbackCutEnv = "LUCY_TEST_HANDBACK_CUT"

func killDuringHandback(t *testing.T, dir, cut string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHandbackCrashHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), killEnv+"="+dir, handbackCutEnv+"="+cut)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL ||
		!strings.Contains(string(out), "handback cut "+cut+"\n") {
		t.Fatalf("child did not reach %s and die with SIGKILL: %v\n%s", cut, err, out)
	}
}

// TestHandbackCrashHelper runs the daemon and calls the handback API on its socket.
// Its connection-local trigger injects SIGKILL before SQLite commits the selected
// write. Reopening the database uses the normal driver without the trigger.
func TestHandbackCrashHelper(t *testing.T) {
	dir, cut := os.Getenv(killEnv), os.Getenv(handbackCutEnv)
	if cut == "" {
		t.Skip("helper process for TestHandbackGroundsFromTheLog")
	}
	testenv.IsolateIn(t, dir)
	o := opts(dir)
	o.WorktreeRoot = filepath.Join(dir, "pool")
	if err := sqlite.RegisterScalarFunction("handback_cut", 2,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			if fmt.Sprintf("%s@%s", args[0], args[1]) != cut {
				return nil, nil
			}
			fmt.Println("handback cut", cut)
			return nil, syscall.Kill(os.Getpid(), syscall.SIGKILL)
		}); err != nil {
		t.Fatal(err)
	}
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, dsn string) error {
		if !strings.HasPrefix(dsn, o.DBPath+"?") || !strings.Contains(dsn, "_txlock=immediate") {
			return nil
		}
		_, err := conn.ExecContext(t.Context(), `CREATE TEMP TRIGGER handback_crash AFTER INSERT ON main.events
			WHEN EXISTS (SELECT 1 FROM main.events
				WHERE stream = 'takeover/acme/ship-web' AND type = 'takeover.handed_back')
			BEGIN SELECT handback_cut(NEW.type, NEW.stream); END`, nil)
		return err
	})

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	reply := make(chan error, 1)
	o.OnReady = func(socket string) {
		go func() {
			defer stop()
			c := client.New(socket, "test", "0")
			defer c.Close()
			_, err := c.Handback(ctx, api.HandbackParams{Org: "acme", Class: "ship-web"})
			reply <- err
		}()
	}
	if err := Run(ctx, o); err != nil {
		t.Fatalf("daemon stopped before reaching cut: %v", err)
	}
	t.Fatalf("handback returned before reaching cut: %v", <-reply)
}
