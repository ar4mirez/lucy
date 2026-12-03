package server

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/remote"
	"github.com/ar4mirez/lucy/internal/takeover"
)

// Only a paired device with decide can hand back a class. A refusal must leave
// ownership and the command's audit untouched.
func TestHandbackDeviceScope(t *testing.T) {
	ctx := context.Background()
	r := startRemote(t, nil, func(o *Options) {
		o.Handback = func(ctx context.Context, org, class, actor string) (api.HandbackResult, error) {
			_, err := takeover.BeginHandback(ctx, o.Store, org, class, actor)
			return api.HandbackResult{Org: org, Class: class, Flights: []api.HandbackFlight{}}, err
		}
	})
	const org, class = "acme", "ship-web"
	stream := takeover.Stream(org, class)
	if _, err := r.store.Append(ctx, stream, eventstore.NoStream, "owner", takeover.Taken{Org: org, Class: class}); err != nil {
		t.Fatal(err)
	}
	_, read, err := remote.Register(ctx, r.store, "owner", "reader", []api.Scope{api.ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	id, decide, err := remote.Register(ctx, r.store, "owner", "decider", []api.Scope{api.ScopeDecide})
	if err != nil {
		t.Fatal(err)
	}
	const params = `{"org":"acme","class":"ship-web"}`
	if _, resp := r.call(t, read, api.MethodHandback, params); resp.Error == nil || resp.Error.Code != api.CodeForbidden {
		t.Fatalf("read scope: %+v", resp)
	}
	if rec, _, err := takeover.Get(ctx, r.store, org, class); err != nil || rec.State != takeover.Held {
		t.Fatalf("forbidden handback changed the class: %+v %v", rec, err)
	}
	_, resp := r.call(t, decide, api.MethodHandback, params)
	var result api.HandbackResult
	if resp.Error != nil || json.Unmarshal(resp.Result, &result) != nil || result.Class != class || result.Flights == nil {
		t.Fatalf("decide scope: %+v %+v", resp, result)
	}
	rec, _, err := takeover.Get(ctx, r.store, org, class)
	if err != nil || rec.State != takeover.HandedBack || rec.ChangedBy != "https/device/"+id {
		t.Fatalf("the device's handback: %+v %v", rec, err)
	}
	audit, err := r.store.ReadStream(ctx, CommandStream, 0, 100)
	if err != nil || len(audit) != 1 || audit[0].Actor != rec.ChangedBy {
		t.Fatalf("the handback command audit: %+v %v", audit, err)
	}
}
