package daemon

import (
	"log/slog"
	"sync"

	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/server"
	"github.com/ar4mirez/lucy/internal/spec"
)

// sandboxProviders are the Sandbox provider types the daemon opens.
var sandboxProviders = sandbox.Providers{berth.Type: berth.Open}

// placementSet holds each org's Sandbox provider, opened from its Sandbox binding in the config the
// daemon runs on: what proves a container run's processes are placed in the org's container
// (runner.placed, D16). A binding that does not open, a provider that proves no placement, or an
// org with more than one binding is logged and not used: that org's container runs cannot be
// placed, and they fail.
type placementSet struct {
	log *slog.Logger
	mu  sync.Mutex
	by  map[string]server.PlacementSource
}

// set opens the Sandbox bindings among rs.
func (p *placementSet) set(rs []spec.Resource) {
	by := map[string]server.PlacementSource{}
	several := map[string]bool{}
	for _, r := range rs {
		if r.Kind != "AdapterBinding" || r.Spec["interface"] != sandbox.Interface {
			continue
		}
		b, err := sandbox.BindingFrom(r)
		if err != nil {
			p.log.Warn("Sandbox binding not used: its org's container runs cannot be placed", "binding", r.ID(), "err", err)
			continue
		}
		if _, ok := by[b.Namespace]; ok || several[b.Namespace] {
			several[b.Namespace] = true
			delete(by, b.Namespace)
			p.log.Warn("several Sandbox bindings for one org: none is used, and its container runs cannot be placed", "org", b.Namespace)
			continue
		}
		prov, err := sandboxProviders.Open(b)
		if err != nil {
			p.log.Warn("Sandbox binding not used: its org's container runs cannot be placed", "binding", r.ID(), "err", err)
			continue
		}
		src, ok := prov.(server.PlacementSource)
		if !ok {
			p.log.Warn("Sandbox provider proves no placement: its org's container runs cannot be placed", "binding", r.ID(), "type", b.Type)
			continue
		}
		by[b.Namespace] = src
	}
	p.mu.Lock()
	p.by = by
	p.mu.Unlock()
}

// get is the org's provider, or nil when it has none.
func (p *placementSet) get(org string) (server.PlacementSource, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.by[org], nil
}
