//go:build unix

package runner

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/pilotio"
	"github.com/ar4mirez/lucy/internal/resourcepolicy"
)

// A bounded container Pilot's checkout goes once its work is safe elsewhere, and stays, named in the
// run's events, when it is the only place that holds the work or its state cannot be read.
func TestResourceContainerCheckoutIsKeptOnlyForUnverifiedWork(t *testing.T) {
	handoff := resourcepolicy.Session{Turns: 1, HandoffSeconds: 20}
	roomy := resourcepolicy.Session{Turns: 100, HandoffSeconds: 20}
	for _, tc := range []struct {
		name, work string
		session    resourcepolicy.Session
		outcome    Outcome
		why        string
		kept       bool
	}{
		{"done", "push", roomy, OutcomeDone, "", false},
		{"done, state unknown", "broken", roomy, OutcomeDone, "", true},
		{"verified handoff", "push", handoff, OutcomeHandoff, "", false},
		{"handoff with nothing done", "", handoff, OutcomeHandoff, "", false},
		{"uncommitted work", "dirty", handoff, OutcomeNeedsOwner, "not committed", true},
		{"commit not sent", "unsent", handoff, OutcomeNeedsOwner, "not sent to its Git socket", true},
		{"handoff, state unknown", "broken", handoff, OutcomeNeedsOwner, "could not be established", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := sessionScript(t, scriptFinished)
			if tc.session == handoff {
				script = sessionScript(t, scriptHandoff)
			}
			r := boundedCheckoutRun(t, tc.work, 0, unbound(t), tc.session, script)
			if r.res.Outcome != tc.outcome || !strings.Contains(r.res.Reason, tc.why) {
				t.Fatalf("result %+v; events %q", r.res, r.lines)
			}
			if tc.outcome == OutcomeNeedsOwner && r.res.Need != NeedHandoff {
				t.Fatalf("result %+v", r.res)
			}
			if tc.work == "push" {
				if head := gitIn(t, r.slot, "rev-parse", "HEAD"); head == r.base {
					t.Fatal("the checkpoint was not taken into the run's work tree")
				}
			}
			dir := filepath.Join(r.workdir, runDirName()+"-2"+pilotio.RetainedCheckoutSuffix)
			_, err := os.Lstat(dir)
			if tc.kept != (err == nil) || err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("kept %v, want %v (%v); events %q", err == nil, tc.kept, err, r.lines)
			}
			if named := strings.Contains(strings.Join(r.lines, "|"), "kept the Pilot's checkout "+dir); named != tc.kept {
				t.Fatalf("the events name a kept checkout: %v; %q", named, r.lines)
			}
		})
	}
}
