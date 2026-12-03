package spec

import (
	"strconv"
	"strings"
	"testing"
)

// A Flight's spec.class is optional, and the schema admits exactly what ValidClass does (D17).
func TestFlightClass(t *testing.T) {
	const flight = "apiVersion: lucy/v1alpha1\nkind: Flight\nmetadata: { name: f, namespace: acme }\n"
	wantReason(t, admitYAML(t, flight+"spec: {}\n"), ReasonAdmitted)
	for class, valid := range map[string]bool{
		"docs": true, "ship-lucy": true, "0": true, "a-": true, strings.Repeat("a", 32): true,
		"": false, "-docs": false, "Docs": false, "ship_lucy": false, "ship lucy": false, "docs/x": false,
		"docs\n": false, "dócs": false, strings.Repeat("a", 33): false,
	} {
		if got := ValidClass(class); got != valid {
			t.Errorf("ValidClass(%q) = %t, want %t", class, got, valid)
		}
		r := admitYAML(t, flight+"spec: { class: "+strconv.Quote(class)+" }\n")
		if r.Valid() != valid {
			t.Errorf("class %q: admitted %t, want %t (%v)", class, r.Valid(), valid, r.Errors)
		}
	}
	wantReason(t, admitYAML(t, flight+"spec: { class: 3 }\n"), ReasonSchemaViolation)
}
