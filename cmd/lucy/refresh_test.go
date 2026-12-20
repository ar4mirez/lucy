package main

import (
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/decision"
)

// A merge no approval clears (issue 284) is shown as waiting on lucy, and the dashboard's approve
// key refuses it.
func TestAMergeWaitingOnLucyIsNotApprovable(t *testing.T) {
	row := decision.Row{Seq: 7, Kind: decision.KindMerge, Org: "acme", Subject: "f1", Waiting: "merge gates did not pass: proof-verified: no lucy proof of the head commit"}
	d := api.CatalogDecision{ID: row.ID(), Kind: row.Kind, Org: row.Org, Subject: row.Subject, Waiting: row.Waiting}
	for _, o := range row.Options() {
		d.Options = append(d.Options, api.CatalogOption{ID: o.ID, Description: o.Description})
	}
	var out strings.Builder
	writeDecisions(&out, api.CatalogList{Decisions: []api.CatalogDecision{d}})
	for _, want := range []string{"lucy refresh f1", "waiting on lucy: merge gates did not pass: proof-verified"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lucy decisions does not say %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "lucy approve") {
		t.Errorf("lucy decisions offers an approval:\n%s", out.String())
	}
	if got := resourceOf(d).Spec.Options; len(got) != 1 || got[0].ID != "refresh" {
		t.Errorf("the resource's options %+v", got)
	}
	if _, refusal := decideTarget(d); !strings.Contains(refusal, "lucy refresh f1") {
		t.Errorf("the dashboard's refusal %q", refusal)
	}
	d.Waiting = ""
	if _, refusal := decideTarget(d); refusal != "" {
		t.Errorf("a merge waiting on the owner is refused: %q", refusal)
	}
}
