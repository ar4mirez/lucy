package runner

import (
	"errors"
	"testing"
)

func TestRoutingRetriesRequireRepeatedQualityFailuresAndACompleteCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name    string
		results []bool
		need    string
		issue   string
		want    bool
	}{
		{"review", []bool{true, true, true}, NeedReview, "", true},
		{"checks", []bool{true, false, true}, NeedChecks, "", true},
		{"one quality failure", []bool{false, false, true}, NeedChecks, "", false},
		{"terminal infrastructure failure", []bool{true, true, false}, NeedChecks, "", false},
		{"review unavailable", []bool{true, true, true}, NeedReviewUnavailable, "", false},
		{"dirty checkpoint", []bool{true, true, true}, NeedChecks, "uncommitted work", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pe := &processExecution{routingCandidate: true, need: tc.need, handoffCheckpoint: func() string {
				return tc.issue
			}}
			for _, quality := range tc.results {
				pe.recordQualityFailure(quality)
			}
			pe.verifyRoutingRetry()
			if got := pe.outcome(errors.New("exit")).RoutingRetry; got != tc.want {
				t.Fatalf("retry = %v, want %v", got, tc.want)
			}
		})
	}
}
