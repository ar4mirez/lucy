package resourcepolicy

import (
	"encoding/hex"
	"regexp"

	"github.com/ar4mirez/lucy/internal/harness"
)

// The qualification corpus is the executable conformance corpus at this revision. Bump when its
// executable scenarios or invariants change, so an earlier qualification must be repeated.
const RoutingCorpus = "v1-routing-1"

const (
	RoutingMinTasks = 10
	RoutingRepeats  = 3
)

// RoutingProof is produced by the trusted qualification workflow. The event envelope records the
// date. No API or config loader accepts this payload from a caller.
type RoutingProof struct {
	ClassRevision string            `json:"class_revision"`
	Candidate     harness.Selection `json:"candidate"`
	Reference     harness.Selection `json:"reference"`
	CorpusVersion string            `json:"corpus_version"`
	CorpusPassed  bool              `json:"corpus_passed"`
	BenchEvidence string            `json:"bench_evidence"`
	BenchPassed   bool              `json:"bench_passed"`
	Trials        []RoutingTrial    `json:"trials"`
}

type RoutingTrial struct {
	ID                 string `json:"id"`
	Digest             string `json:"digest"`
	CandidateCompleted int    `json:"candidate_completed"`
	CandidatePassed    int    `json:"candidate_passed"`
	ReferenceCompleted int    `json:"reference_completed"`
	ReferencePassed    int    `json:"reference_passed"`
}

func (RoutingProof) EventType() string { return "routing.proof" }
func (RoutingProof) EventVersion() int { return 1 }

// Match checks the proof's identity and all three verdicts. Live bench evidence is rechecked
// separately so a regression invalidates even a proof that was previously accepted.
func (p RoutingProof) Match(revision string, candidate, reference harness.Selection) string {
	if p.ClassRevision != revision || p.Candidate != candidate || p.Reference != reference || p.CorpusVersion != RoutingCorpus {
		return "proof_stale"
	}
	if !digest(p.BenchEvidence) || len(p.Trials) < RoutingMinTasks {
		return "proof_incomplete"
	}
	ids, digests := map[string]bool{}, map[string]bool{}
	passed := p.CorpusPassed && p.BenchPassed
	for _, t := range p.Trials {
		if !trialID.MatchString(t.ID) || ids[t.ID] || digests[t.Digest] || !digest(t.Digest) ||
			t.CandidateCompleted != RoutingRepeats || t.ReferenceCompleted != RoutingRepeats ||
			t.CandidatePassed < 0 || t.CandidatePassed > RoutingRepeats ||
			t.ReferencePassed < 0 || t.ReferencePassed > RoutingRepeats {
			return "proof_incomplete"
		}
		ids[t.ID], digests[t.Digest] = true, true
		passed = passed && t.ReferencePassed > 0 && t.CandidatePassed >= t.ReferencePassed
	}
	if !passed {
		return "proof_failed"
	}
	return ""
}

var trialID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func digest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func RoutingStream(org, runway, class string) string {
	return "routing/" + org + "/" + runway + "/" + class
}

// RoutingRegression invalidates the observed evidence until qualification records a new proof.
type RoutingRegression struct {
	ProofSeq int64  `json:"proof_seq"`
	Reason   string `json:"reason"`
}

func (RoutingRegression) EventType() string { return "routing.regressed" }
func (RoutingRegression) EventVersion() int { return 1 }
