package sandbox

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// CheckEgress takes host names, optionally under *., and provider presets, at most MaxEgressHosts
// of them and none twice, as the Runway schema does.
func TestCheckEgress(t *testing.T) {
	ok := []string{"proxy.golang.org", "*.npmjs.org", "@python", "files.pythonhosted.org", "a-b.c0.example"}
	if got, err := CheckEgress(ok); err != nil || !slices.Equal(got, ok) {
		t.Fatalf("CheckEgress(%q) = %q, %v", ok, got, err)
	}
	if got, err := CheckEgress(nil); err != nil || len(got) != 0 {
		t.Fatalf("an empty set: %q, %v", got, err)
	}
	for _, bad := range []string{"", "localhost", "10.0.0.1", "Proxy.golang.org", "https://proxy.golang.org", "proxy.golang.org:443",
		"proxy.golang.org.", "*", "*.", "a.*.org", "@", "@Go", "-a.org", "a-.org", "a..org", strings.Repeat("a", 64) + ".org", "proxy.golang.org/x"} {
		if _, err := CheckEgress([]string{bad}); err == nil {
			t.Errorf("CheckEgress accepted %q", bad)
		}
	}
	if _, err := CheckEgress([]string{"a.org", "a.org"}); err == nil {
		t.Error("CheckEgress accepted a host twice")
	}
	many := make([]string, MaxEgressHosts+1)
	for i := range many {
		many[i] = "h" + strconv.Itoa(i) + ".org"
	}
	if _, err := CheckEgress(many[:MaxEgressHosts]); err != nil {
		t.Errorf("CheckEgress refused %d hosts: %v", MaxEgressHosts, err)
	}
	if _, err := CheckEgress(many); err == nil {
		t.Errorf("CheckEgress accepted %d hosts", len(many))
	}
}
