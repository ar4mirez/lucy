package sim

import (
	"context"
	"fmt"
	"sync"

	"github.com/ar4mirez/lucy/internal/policy"
)

// Takeovers is the simulation's takeover gate for merges (D17). A simulated Runway is a local
// fixture, which passes as it always has, until a test suspends or hands back a class: from then on
// a merge of a flight of that class is refused, as the daemon's gate refuses it.
type Takeovers struct {
	mu      sync.Mutex
	refused map[string]string // class -> why
}

// Suspend refuses every merge of class from now on, as a suspension does.
func (t *Takeovers) Suspend(class, why string) {
	t.refuse(class, fmt.Sprintf("class %s is suspended (%s): no new dispatch and no merge until it is taken over again", class, why))
}

// HandBack refuses every merge of class from now on, as a handback does.
func (t *Takeovers) HandBack(class string) {
	t.refuse(class, fmt.Sprintf("class %s was handed back: lucy holds it no longer", class))
}

// Hold lets class merge again, as a new takeover does.
func (t *Takeovers) Hold(class string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.refused, class)
}

func (t *Takeovers) refuse(class, why string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.refused == nil {
		t.refused = map[string]string{}
	}
	t.refused[class] = why
}

// MergeRefusal implements tower.Takeover.
func (t *Takeovers) MergeRefusal(_ context.Context, _, _, class string, _ policy.Posture) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.refused[class], nil
}
