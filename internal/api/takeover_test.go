package api

import (
	"encoding/json"
	"testing"
	"time"
)

// The oracle is D17's contract for the existing supervisor: lucy takeover ls --json writes
// takeover.list's result, version 1, whose field names, states and timestamps are pinned here. A
// change that breaks this test changes the contract: it needs a new TakeoverListVersion, and the
// existing supervisor a change of its own.
func TestTakeoverListContract(t *testing.T) {
	at := time.Date(2026, 12, 3, 10, 4, 5, 0, time.UTC)
	list := TakeoverList{Version: TakeoverListVersion, Takeovers: []TakeoverRecord{{
		Org: "acme", Class: "ship-lucy", State: "suspended", Why: "the bench gate shut", Shape: "ship", Posture: "owner",
		Runways: []TakeoverRunway{{Name: "lucy", Repository: "ar4mirez/lucy", Remote: "https://github.com/ar4mirez/lucy.git", Branch: "main",
			Posture: "owner", RequiredChecks: []string{"ci"}}},
		Evidence: TakeoverEvidence{
			Shadow:  TakeoverShadow{Tasks: 2, Matching: 1, Stricter: 1, Verdict: "stricter"},
			Bench:   TakeoverBench{Cases: 3, Blocking: 3, Caught: 3, CaughtPercent: 100, MinCaught: 3, Open: true},
			Sandbox: TakeoverSandbox{Binding: "acme/AdapterBinding/berth", Type: "berth"}},
		Reason: "the shadow and bench agree", TakenBy: "local/uid/1000", TakenAt: at, TakenSeq: 41,
		ChangedBy: "daemon", ChangedAt: at.Add(time.Hour), ChangedSeq: 57,
	}}}
	b, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"version":1,"takeovers":[{"org":"acme","class":"ship-lucy","state":"suspended","why":"the bench gate shut",` +
		`"shape":"ship","posture":"owner","runways":[{"name":"lucy","repository":"ar4mirez/lucy","remote":"https://github.com/ar4mirez/lucy.git",` +
		`"branch":"main","posture":"owner","required_checks":["ci"]}],"evidence":{"shadow":{"tasks":2,"matching":1,"stricter":1,"different":0,` +
		`"looser":0,"not_replayed":0,"failed":0,"verdict":"stricter"},"bench":{"cases":3,"blocking":3,"caught":3,"caught_percent":100,` +
		`"min_caught":3,"open":true},"sandbox":{"binding":"acme/AdapterBinding/berth","type":"berth"}},"reason":"the shadow and bench agree",` +
		`"taken_by":"local/uid/1000","taken_at":"2026-12-03T10:04:05Z","taken_seq":41,"changed_by":"daemon",` +
		`"changed_at":"2026-12-03T11:04:05Z","changed_seq":57}]}`
	if string(b) != want {
		t.Fatalf("the contract changed:\n%s\nwant\n%s", b, want)
	}
	// An empty list is an empty array, never null: a reader tells "none" from "unknown".
	if b, _ := json.Marshal(TakeoverList{Version: TakeoverListVersion, Takeovers: []TakeoverRecord{}}); string(b) != `{"version":1,"takeovers":[]}` {
		t.Fatalf("empty: %s", b)
	}
}
