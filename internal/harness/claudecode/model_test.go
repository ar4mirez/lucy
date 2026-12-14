package claudecode_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/ar4mirez/lucy/internal/gateway"
	"github.com/ar4mirez/lucy/internal/harness"
	"github.com/ar4mirez/lucy/internal/harness/claudecode"
)

// A session with a model socket is pointed at the gateway's model route there and given no
// credential; one without is started as before.
func TestASessionReachesItsModelThroughTheSocket(t *testing.T) {
	a := claudecode.Adapter{}
	routed := harness.Session{ModelSocket: "/run/berth-mounts/lucy/x.gw"}
	want := []string{"ANTHROPIC_UNIX_SOCKET=/run/berth-mounts/lucy/x.gw", "ANTHROPIC_BASE_URL=http://gateway/" + gateway.ModelRoute}
	if got := a.ModelEnv(routed); !slices.Equal(got, want) {
		t.Fatalf("env %q, want %q", got, want)
	}
	if got := a.ModelEnv(harness.Session{}); got != nil {
		t.Fatalf("env %q without a socket", got)
	}
	if args := a.Args(harness.Session{}); !slices.Contains(args, claudecode.SessionSettings) || slices.Contains(args, claudecode.GatewaySettings) {
		t.Fatalf("args without a socket: %q", args)
	}
	args := a.Args(routed)
	if !slices.Contains(args, claudecode.GatewaySettings) || slices.Contains(args, claudecode.SessionSettings) {
		t.Fatalf("args with a socket: %q", args)
	}
	// The gateway settings add only the placeholder's helper: nothing is allowed by them.
	var settings struct {
		Permissions  struct{ Allow []string } `json:"permissions"`
		APIKeyHelper string                   `json:"apiKeyHelper"`
	}
	if err := json.Unmarshal([]byte(claudecode.GatewaySettings), &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Permissions.Allow) != 0 || settings.APIKeyHelper != "echo lucy-gateway" {
		t.Fatalf("gateway settings %+v", settings)
	}
}
