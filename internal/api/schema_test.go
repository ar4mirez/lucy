package api

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"slices"
	"testing"
)

var update = flag.Bool("update", false, "rewrite openrpc.json from the method table")

// TestOpenRPCDocument checks the committed OpenRPC document matches the method table; with
// -update (`mise run api-schema`) it rewrites it.
func TestOpenRPCDocument(t *testing.T) {
	want, err := OpenRPC()
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile("openrpc.json", want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !bytes.Equal(Document, want) {
		t.Error("internal/api/openrpc.json is stale: run `mise run api-schema`")
	}
	var doc struct {
		OpenRPC string `json:"openrpc"`
		Methods []struct {
			Name   string `json:"name"`
			Params []struct {
				Name string `json:"name"`
			} `json:"params"`
		} `json:"methods"`
	}
	if err := json.Unmarshal(want, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenRPC == "" || len(doc.Methods) != len(Methods()) {
		t.Errorf("document has %d methods, table has %d", len(doc.Methods), len(Methods()))
	}
}

// TestOmitzeroOptional checks a result member tagged omitzero, absent from the wire when zero, is
// not listed as required in the published document.
func TestOmitzeroOptional(t *testing.T) {
	var doc struct {
		Methods []struct {
			Name   string `json:"name"`
			Result struct {
				Schema struct {
					Required   []string       `json:"required"`
					Properties map[string]any `json:"properties"`
				} `json:"schema"`
			} `json:"result"`
		} `json:"methods"`
	}
	if err := json.Unmarshal(Document, &doc); err != nil {
		t.Fatal(err)
	}
	optional := map[string]string{"status.get": "remote", "resources.list": "last_reload"}
	for _, m := range doc.Methods {
		field, ok := optional[m.Name]
		if !ok {
			continue
		}
		delete(optional, m.Name)
		if _, ok := m.Result.Schema.Properties[field]; !ok {
			t.Errorf("%s: result has no %s member", m.Name, field)
		}
		if slices.Contains(m.Result.Schema.Required, field) {
			t.Errorf("%s: %s is listed as required but is omitted when zero", m.Name, field)
		}
	}
	for name := range optional {
		t.Errorf("method %s not in the document", name)
	}
}

// hasRequired reports whether a params struct declares a required field.
func hasRequired(t reflect.Type) bool {
	for i := range t.NumField() {
		if parseBounds(t.Field(i)).required {
			return true
		}
	}
	return false
}

// TestMethodTable checks every declared method is well formed: a valid name, a scope, a params
// struct whose bounds parse, and a result type the schema generator understands.
func TestMethodTable(t *testing.T) {
	seen := map[string]bool{}
	for _, m := range Methods() {
		if !methodName.MatchString(m.Name) || seen[m.Name] {
			t.Errorf("bad or duplicate method name %q", m.Name)
		}
		seen[m.Name] = true
		if m.Scope == "" || m.Summary == "" || m.Group == "" {
			t.Errorf("%s: missing scope, summary or group", m.Name)
		}
		if m.Mutating && m.Group != "command" {
			t.Errorf("%s: a mutating method must be a command", m.Name)
		}
		if err := DecodeParams(nil, m.NewParams()); err != nil && !hasRequired(m.Params) {
			t.Errorf("%s: empty params refused: %v (only methods with required params may refuse them)", m.Name, err)
		}
		schemaOf(m.Params, bounds{}, true)
		if _, ok := Lookup(m.Name); !ok {
			t.Errorf("Lookup(%q) failed", m.Name)
		}
	}
	if _, ok := Lookup("nope"); ok {
		t.Error("Lookup found an undeclared method")
	}
}
