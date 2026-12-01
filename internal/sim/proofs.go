package sim

import (
	"context"
	"sync"

	"github.com/ar4mirez/lucy/internal/policy"
)

// Proofs is the simulation's proof checker (LUCY-VAL-007): every pull request's head has a verified
// lucy proof and a diff with no blocked path, unless a test says otherwise with Fail.
type Proofs struct {
	mu   sync.Mutex
	fail map[string]policy.Gate // head -> the gate that fails
	all  *policy.Gate           // the gate that fails for every head, when set
}

// FailAll makes merge gate name fail for every head, with why.
func (p *Proofs) FailAll(name, why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.all = &policy.Gate{Name: name, Why: why}
}

// Fail makes head's merge gate name fail, with why.
func (p *Proofs) Fail(head, name, why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail == nil {
		p.fail = map[string]policy.Gate{}
	}
	p.fail[head] = policy.Gate{Name: name, Why: why}
}

// MergeGates implements tower.Proofs.
func (p *Proofs) MergeGates(_ context.Context, _, _, head string) ([]policy.Gate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f, failing := p.fail[head]
	if !failing && p.all != nil {
		f, failing = *p.all, true
	}
	var out []policy.Gate
	for _, name := range policy.MergeGates {
		g := policy.Gate{Name: name, Passed: true}
		if failing && f.Name == name {
			g = f
		}
		out = append(out, g)
	}
	return out, nil
}
