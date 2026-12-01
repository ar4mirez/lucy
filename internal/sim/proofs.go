package sim

import (
	"context"
	"sync"

	"github.com/ar4mirez/lucy/internal/policy"
)

// Proofs is the simulation's proof checker (LUCY-VAL-007): every pull request's head has a verified
// lucy proof and a diff with no blocked path, unless a test says otherwise with FailAll.
type Proofs struct {
	mu  sync.Mutex
	all *policy.Gate // the gate that fails for every head, when set
}

// FailAll makes merge gate name fail for every head, with why.
func (p *Proofs) FailAll(name, why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.all = &policy.Gate{Name: name, Why: why}
}

// MergeGates implements tower.Proofs.
func (p *Proofs) MergeGates(context.Context, string, string, string) ([]policy.Gate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []policy.Gate
	for _, name := range policy.MergeGates {
		g := policy.Gate{Name: name, Passed: true}
		if p.all != nil && p.all.Name == name {
			g = *p.all
		}
		out = append(out, g)
	}
	return out, nil
}
