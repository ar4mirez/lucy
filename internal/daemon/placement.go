package daemon

import (
	"log/slog"
	"sync"

	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/server"
	"github.com/ar4mirez/lucy/internal/spec"
	"github.com/ar4mirez/lucy/internal/takeover"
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
	// bindings is the binding each org's provider in by was opened from, for a takeover's evidence.
	bindings map[string]takeover.SandboxEvidence
}

// set opens the Sandbox bindings among rs.
func (p *placementSet) set(rs []spec.Resource) {
	type binding struct {
		id string
		b  sandbox.Binding
	}
	bindings := map[string][]binding{}
	for _, r := range rs {
		if r.Kind != "AdapterBinding" || r.Spec["interface"] != sandbox.Interface {
			continue
		}
		b, err := sandbox.BindingFrom(r)
		if err != nil {
			p.log.Warn("Sandbox binding not used: its org's container runs cannot be placed", "binding", r.ID(), "err", err)
			continue
		}
		bindings[b.Namespace] = append(bindings[b.Namespace], binding{r.ID(), b})
	}
	by := map[string]server.PlacementSource{}
	opened := map[string]takeover.SandboxEvidence{}
	for org, bs := range bindings {
		if len(bs) > 1 {
			p.log.Warn("several Sandbox bindings for one org: none is used, and its container runs cannot be placed", "org", org)
			continue
		}
		id, b := bs[0].id, bs[0].b
		prov, err := sandboxProviders.Open(b)
		if err != nil {
			p.log.Warn("Sandbox binding not used: its org's container runs cannot be placed", "binding", id, "err", err)
			continue
		}
		src, ok := prov.(server.PlacementSource)
		if !ok {
			p.log.Warn("Sandbox provider proves no placement: its org's container runs cannot be placed", "binding", id, "type", b.Type)
			continue
		}
		by[org] = src
		opened[org] = takeover.SandboxEvidence{Binding: id, Type: b.Type}
	}
	p.mu.Lock()
	p.by, p.bindings = by, opened
	p.mu.Unlock()
}

// sandbox is the org's Sandbox binding that opened, and false when it has none.
func (p *placementSet) sandbox(org string) (takeover.SandboxEvidence, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.bindings[org]
	return b, ok
}

// get is the org's provider, or nil when it has none.
func (p *placementSet) get(org string) (server.PlacementSource, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.by[org], nil
}
