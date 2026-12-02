package daemon

import (
	"io"
	"log/slog"
	"testing"

	"github.com/ar4mirez/lucy/internal/sandbox"
	"github.com/ar4mirez/lucy/internal/sandbox/berth"
	"github.com/ar4mirez/lucy/internal/spec"
)

func sandboxBinding(org, name string, config map[string]any) spec.Resource {
	return spec.Resource{
		APIVersion: spec.CoreAPIVersion,
		Kind:       "AdapterBinding",
		Metadata:   spec.Metadata{Name: name, Namespace: org},
		Spec:       map[string]any{"interface": sandbox.Interface, "type": berth.Type, "version": "1.0.0", "config": config},
	}
}

func TestPlacementSetOneBindingPerOrg(t *testing.T) {
	p := &placementSet{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	p.set([]spec.Resource{
		sandboxBinding("acme", "broken", map[string]any{}),
		sandboxBinding("acme", "berth", map[string]any{"socket": "/tmp/acme-berth.sock"}),
		sandboxBinding("globex", "berth", map[string]any{"socket": "/tmp/globex-berth.sock"}),
	})
	for _, c := range []struct {
		org  string
		want bool
	}{{"acme", false}, {"globex", true}, {"initech", false}} {
		src, err := p.get(c.org)
		if err != nil {
			t.Fatalf("%s: %v", c.org, err)
		}
		if got := src != nil; got != c.want {
			t.Errorf("%s has a placement source: %v, want %v", c.org, got, c.want)
		}
	}
}
