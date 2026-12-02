package capability

import (
	"context"
	"errors"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
)

// ForgePrefix starts the daemon's forge principal, forge/<org>.
const ForgePrefix = "forge/"

const (
	forgeTTL         = 2 * time.Minute
	forgeRenewBefore = 30 * time.Second
)

type forgeToken struct {
	token   string
	route   string
	expires time.Time
}

// IsForge reports whether c is the daemon's forge capability for its org.
func (c Capability) IsForge() bool {
	return c.Org != "" && c.Run == ForgePrefix+c.Org && c.Fence == 0
}

// IssueForge supplies the daemon with an in-process capability for its org's forge route.
// It reuses the org's token for the same route until 30 seconds before expiry. Every minted
// token is recorded and revocable. The gateway requires a daemon-only route to use it.
func (i *Issuer) IssueForge(ctx context.Context, org, route string) (string, Capability, error) {
	if org == "" || route == "" {
		return "", Capability{}, errors.New("capability: IssueForge needs an org and its forge route")
	}
	i.forgeMu.Lock()
	defer i.forgeMu.Unlock()

	now := i.now().UTC()
	if cached := i.forge[org]; cached.route == route && now.Before(cached.expires.Add(-forgeRenewBefore)) {
		c, err := i.Verify(ctx, cached.token, org, route)
		if err != nil {
			return "", Capability{}, err
		}
		return cached.token, c, nil
	}
	token, c, ev, err := mint(Capability{Org: org, Run: ForgePrefix + org, Routes: []string{route},
		Issued: now, Start: now, Expires: now.Add(forgeTTL)})
	if err != nil {
		return "", Capability{}, err
	}
	if _, err := i.Store.Append(ctx, Stream(org), eventstore.AnyVersion, "daemon", ev); err != nil {
		return "", Capability{}, err
	}
	if i.forge == nil {
		i.forge = make(map[string]forgeToken)
	}
	i.forge[org] = forgeToken{token: token, route: route, expires: c.Expires}
	return token, c, nil
}
