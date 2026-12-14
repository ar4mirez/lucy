package sandbox

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Supervised processes in an org's container (D16): the way a run's Pilot runs there. The runner
// stays on the host; the provider starts the Pilot's process in the org's container, as the
// container's user, and gives it a placement token that proves which container it runs in.

// ProcessSpec is how a supervised process is started.
type ProcessSpec struct {
	Argv      []string          // the command and its arguments, never a shell string
	Cwd       string            // an absolute path in the container; the provider's default when empty
	Env       map[string]string // its variables, on top of the org's own
	Placement bool              // give it a placement token (its path in BERTH_PLACEMENT_FILE)
	// StopGrace is how long a stop waits after SIGTERM before it kills the process's group; the
	// provider's default when zero. A Pilot's process is never restarted.
	StopGrace time.Duration
}

// Process is a supervised process as its provider reports it.
type Process struct {
	Org, Name string
	Argv      []string
	State     string // starting, running, exited or backoff
	PID       int    // 0 when it has none
	StartedAt time.Time
	Exited    bool // it has exited, with ExitCode
	ExitCode  int
	Restarts  int
}

// Mount is a host Unix socket's directory mounted into an org's container.
type Mount struct {
	Name, Source, Target string
	Applied              bool // the running container has it
}

// Tool is a tool pinned in an org's container.
type Tool struct {
	Name, Source, Version string
	Installed             bool // the running container installed it at its start
}

// PlacementKey is a public key that verifies the provider's placement tokens.
type PlacementKey struct {
	ID        string
	PublicKey ed25519.PublicKey
	NotAfter  time.Time // when the last token it signed expires
}

// Processes is a provider that runs supervised processes in an org's container and proves where
// they run (berth, from berth#216). Only the runner's container path uses it.
type Processes interface {
	// StartProcess starts a named process in org's running container. A Pilot's process is never
	// restarted.
	StartProcess(ctx context.Context, org, name string, spec ProcessSpec) (Process, error)
	// Process reads one.
	Process(ctx context.Context, org, name string) (Process, error)
	// StopProcess stops one: SIGTERM, its grace, then SIGKILL of its group; then it is forgotten.
	StopProcess(ctx context.Context, org, name string) (Process, error)
	// Mounts lists org's socket mounts, and whether a change waits for the container's restart.
	Mounts(ctx context.Context, org string) ([]Mount, bool, error)
	// Tools lists org's pinned tools.
	Tools(ctx context.Context, org string) ([]Tool, error)
	// PlacementKeys lists the keys that verify placement tokens.
	PlacementKeys(ctx context.Context) ([]PlacementKey, error)
}

// PlacementClaims are what a placement token says.
type PlacementClaims struct {
	Org                string `json:"org"`
	Container          string `json:"container"`            // the container's id: a recreated one is another
	ContainerStartedAt string `json:"container_started_at"` // as the org's sheet reports started_at
	Process            string `json:"process"`
	Issuer             string `json:"iss"`
	IssuedAt           int64  `json:"iat"`
	Expires            int64  `json:"exp"`
	Nonce              string `json:"nonce"`
}

// The placement token's format (berth's decision 216): a compact JWS signed with Ed25519.
const (
	PlacementType   = "berth-placement+jwt"
	PlacementIssuer = "berth"
	// MaxPlacementTTL is the longest a placement token is good for.
	MaxPlacementTTL = 15 * time.Minute
)

// ErrPlacement is a placement token that does not prove its placement.
var ErrPlacement = errors.New("sandbox: the placement token does not verify")

// VerifyPlacement checks a placement token with the provider's public keys at now: a compact JWS
// with alg EdDSA and typ PlacementType, signed by a listed key not past its not_after, issued by
// berth, naming an org, a container and a process, good for no longer than MaxPlacementTTL,
// issued in the past (a minute's skew allowed) and not expired. Comparing its org, container and
// container_started_at with the org's sheet now is CheckPlacement's.
func VerifyPlacement(token string, keys []PlacementKey, now time.Time) (PlacementClaims, error) {
	var c PlacementClaims
	fail := func(why string) (PlacementClaims, error) {
		return PlacementClaims{}, fmt.Errorf("%w: %s", ErrPlacement, why)
	}
	parts := strings.Split(token, ".")
	if len(token) > 4096 || len(parts) != 3 {
		return fail("not a compact JWS")
	}
	enc := base64.RawURLEncoding
	hb, err1 := enc.DecodeString(parts[0])
	pb, err2 := enc.DecodeString(parts[1])
	sig, err3 := enc.DecodeString(parts[2])
	if errors.Join(err1, err2, err3) != nil {
		return fail("not base64url")
	}
	var h struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
		Kid string `json:"kid"`
	}
	if json.Unmarshal(hb, &h) != nil || h.Alg != "EdDSA" || h.Typ != PlacementType || h.Kid == "" {
		return fail("not a placement token (alg EdDSA, typ " + PlacementType + ")")
	}
	i := slices.IndexFunc(keys, func(k PlacementKey) bool { return k.ID == h.Kid })
	switch {
	case i < 0:
		return fail("signed by a key the provider does not list")
	case len(keys[i].PublicKey) != ed25519.PublicKeySize:
		return fail("its key is not an Ed25519 public key")
	case now.After(keys[i].NotAfter):
		return fail("its key is past its not_after")
	case len(sig) != ed25519.SignatureSize || !ed25519.Verify(keys[i].PublicKey, []byte(parts[0]+"."+parts[1]), sig):
		return fail("the signature does not verify")
	}
	if json.Unmarshal(pb, &c) != nil {
		return fail("its claims are not JSON")
	}
	switch {
	case c.Issuer != PlacementIssuer:
		return fail("not issued by berth")
	case c.Org == "" || c.Container == "" || c.Process == "" || c.ContainerStartedAt == "":
		return fail("it names no org, container, container start or process")
	case c.Expires <= c.IssuedAt || c.Expires-c.IssuedAt > int64(MaxPlacementTTL/time.Second):
		return fail("it is good for longer than a placement token is")
	case now.Unix() >= c.Expires:
		return fail("it has expired")
	case now.Unix() < c.IssuedAt-60:
		return fail("it was issued in the future")
	}
	return c, nil
}

// CheckPlacement says whether verified claims place process in org's container as it runs now:
// the org named, its container running and started when the token says (a recreated container is
// another one).
func CheckPlacement(c PlacementClaims, org, process string, st Status) error {
	switch {
	case c.Org != org:
		return fmt.Errorf("%w: it places the process in org %q, not %q", ErrPlacement, c.Org, org)
	case c.Process != process:
		return fmt.Errorf("%w: it is another process's", ErrPlacement)
	case !st.Running || st.StartedAt == "":
		return fmt.Errorf("%w: org %s's container is not running", ErrPlacement, org)
	case c.ContainerStartedAt != st.StartedAt:
		return fmt.Errorf("%w: it names a container started %s, and org %s's was started %s", ErrPlacement, c.ContainerStartedAt, org, st.StartedAt)
	}
	return nil
}

// Inspection is what an org's container holds, as its provider reports it: each environment
// variable by name with the kind of its value, and every mount. It never holds a value.
type Inspection struct {
	Org   string
	State string // running, stopped or unknown
	// Inspected is true only for a running container whose configuration was read. When false,
	// nothing here says the container is clean, and Reason says why.
	Inspected   bool
	Reason      string
	Sources     []InspectedSource
	Environment []InspectedVar
	Mounts      []InspectedMount
}

// InspectedSource is one source of variables (image, compose, org or processes) and whether the
// provider saw all of it: Status is inspected or unknown.
type InspectedSource struct{ Name, Status, Reason string }

// InspectedVar is a variable by name, where it comes from, the supervised process that has it if
// any, and the kind of its value ("none" when it is not recognised as a secret).
type InspectedVar struct{ Name, Source, Process, Kind string }

// InspectedMount is a mount by its target in the container, never its host path, with the flags the
// provider raised for it.
type InspectedMount struct {
	Kind, Target string
	Flags        []string
}

// Inspector is a provider that can say what an org's container holds without changing it (berth,
// from 0.15.0): what `lucy preflight --check` reads to show no token is in a container
// (LUCY-CRED-005). Both methods only read.
type Inspector interface {
	// Inspect reads what org's container holds. A stopped container is not inspected.
	Inspect(ctx context.Context, org string) (Inspection, error)
	// Mounts lists org's socket mounts with their host paths, and whether a change waits for the
	// container's restart.
	Mounts(ctx context.Context, org string) ([]Mount, bool, error)
}
