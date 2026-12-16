package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

// CheckoutPrefix starts the name of every directory lucy makes in an org's container for a run of
// the org's Runway project: its Pilot checkouts and its checks' directories. It is one prefix for
// each Runway, registered with the provider as a managed checkout of that Runway's repository.
func CheckoutPrefix(org, project string) string {
	sum := sha256.Sum256([]byte(org + "/" + project))
	return "lucy-" + hex.EncodeToString(sum[:6]) + "-"
}

// GitHubRepo is a Runway's repository (owner/name) as a registration names it.
func GitHubRepo(repository string) string { return "github.com/" + repository }

// Checkout is one managed checkout registration of an org's container: the folders under the
// container's workspace whose names start with Prefix are checkouts of one registered repo, which
// an orchestrator makes itself through its relay. A provider that sweeps or refuses other folders
// leaves these alone.
type Checkout struct {
	Prefix string // what the folders' names start with, ending in "-"
	Repo   string // the repo, as host/owner/name
	// Relay is the relay program's absolute path in the container, and SocketDir the directory of
	// its sockets there: a checkout's origin is "ext::<Relay> git-relay <SocketDir>/<socket> %S".
	Relay, SocketDir string
	// Active is false while the repo is not registered for the org: the entry then allows nothing.
	Active bool
}

// Checkouts is a Provider whose containers allow an orchestrator's checkouts only when they are
// registered, from the host: berth, from 0.17.0.
type Checkouts interface {
	// Version is the version of the provider serving.
	Version(ctx context.Context) (string, error)
	// Checkouts lists org's managed checkout registrations.
	Checkouts(ctx context.Context, org string) ([]Checkout, error)
	// SetCheckout adds the registration with c's prefix, or replaces it. It registers no repo: one
	// that is not registered for the org already is refused.
	SetCheckout(ctx context.Context, org string, c Checkout) error
	// Repos lists the repos registered for org, as host/owner/name.
	Repos(ctx context.Context, org string) ([]string, error)
}
