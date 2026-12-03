package server

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/tower"
)

// flights.adopt hands the Tower the class it was given, none included, and refuses one that is not
// a task class before the Tower sees it (D17).
func TestAdoptClass(t *testing.T) {
	var got []string
	f := start(t, os.Geteuid(), 0, func(o *Options) {
		o.Adopt = func(_ context.Context, _, _ string, pr int, class string) (tower.Status, error) {
			got = append(got, class)
			return tower.Status{ID: "hold", PR: pr}, nil
		}
	})
	adopt := func(class string) error {
		return f.client.Call(context.Background(), api.MethodAdopt, api.AdoptParams{Org: "acme", Runway: "web", PR: 5, Class: class}, &api.AdoptResult{})
	}
	for _, bad := range []string{"Deps", "-deps", "deps\n", strings.Repeat("a", 33)} {
		var ae *api.Error
		if err := adopt(bad); !errors.As(err, &ae) || ae.Code != api.CodeInvalidParams {
			t.Errorf("class %q: %v, want invalid params", bad, err)
		}
	}
	if len(got) != 0 {
		t.Fatalf("a refused class reached the Tower: %q", got)
	}
	for _, class := range []string{"deps", ""} {
		if err := adopt(class); err != nil {
			t.Fatalf("class %q: %v", class, err)
		}
	}
	if strings.Join(got, ",") != "deps," {
		t.Fatalf("the Tower got %q", got)
	}
}
