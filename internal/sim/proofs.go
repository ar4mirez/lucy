package sim

import (
	"context"
	"sync"

	"github.com/ar4mirez/lucy/internal/policy"
)

// Proofs is the simulation's proof checker (LUCY-VAL-007): every head lucy pushed through its push
// gate has a verified lucy proof and a diff with no blocked path. A head pushed outside lucy
// (Unproven) has no proof, and a test may fail a gate for every head (FailAll).
type Proofs struct {
	mu       sync.Mutex
	all      *policy.Gate    // the gate that fails for every head, when set
	unproven map[string]bool // heads pushed outside lucy's push gate
}

// Unproven records head as pushed outside lucy's push gate: no proof names it.
func (p *Proofs) Unproven(head string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unproven == nil {
		p.unproven = map[string]bool{}
	}
	p.unproven[head] = true
}

// FailAll makes merge gate name fail for every head, with why.
func (p *Proofs) FailAll(name, why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.all = &policy.Gate{Name: name, Why: why}
}

// MergeGates implements tower.Proofs.
func (p *Proofs) MergeGates(_ context.Context, _, _, head string) ([]policy.Gate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []policy.Gate
	for _, name := range policy.MergeGates {
		g := policy.Gate{Name: name, Passed: true}
		switch {
		case p.unproven[head] && name == policy.GateProofVerified:
			g = policy.Gate{Name: name, Why: "no lucy proof of the head commit: only a commit lucy's push gate cleared merges through lucy"}
		case p.unproven[head]:
			g = policy.Gate{Name: name, Why: "no verified proof names the diff to check"}
		case p.all != nil && p.all.Name == name:
			g = *p.all
		}
		out = append(out, g)
	}
	return out, nil
}
