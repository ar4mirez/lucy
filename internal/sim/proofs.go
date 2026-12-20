package sim

import (
	"context"
	"sync"

	"github.com/ar4mirez/lucy/internal/policy"
	"github.com/ar4mirez/lucy/internal/tower"
)

// Proofs is the simulation's proof checker (LUCY-VAL-007): a head has a verified lucy proof and a
// diff with no blocked path only when lucy's push gate produced it (Prove); every other head has no
// proof. A test may also fail a gate for every head (FailAll).
type Proofs struct {
	mu     sync.Mutex
	all    *policy.Gate    // the gate that fails for every head, when set
	proven map[string]bool // heads lucy's push gate produced
}

// Prove records head as pushed through lucy's push gate: a verified proof names it.
func (p *Proofs) Prove(head string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.proven == nil {
		p.proven = map[string]bool{}
	}
	p.proven[head] = true
}

// Proven reports whether head was pushed through lucy's push gate, so a verified proof names it.
func (p *Proofs) Proven(head string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.proven[head]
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
		case !p.proven[head] && name == policy.GateProofVerified:
			g = policy.Gate{Name: name, Why: "no lucy proof of the head commit: only a commit lucy's push gate cleared merges through lucy"}
		case !p.proven[head]:
			g = policy.Gate{Name: name, Why: tower.WhyNoProvenDiff}
		case p.all != nil && p.all.Name == name:
			g = *p.all
		}
		out = append(out, g)
	}
	return out, nil
}
