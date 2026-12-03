package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/takeover"
	"github.com/ar4mirez/lucy/internal/tower"
)

func TestHandbackCommand(t *testing.T) {
	sock := startDaemonWith(t, func(db string) {
		ctx := context.Background()
		reg, err := daemon.Registry()
		if err != nil {
			t.Fatal(err)
		}
		st, err := eventstore.Open(ctx, db, eventstore.Options{Registry: reg, Projectors: daemon.Projectors(),
			SnapshotDir: filepath.Join(filepath.Dir(db), "snapshots")})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if _, err := st.Append(ctx, takeover.Stream("acme", "ship-web"), eventstore.NoStream, "owner",
			takeover.Taken{Org: "acme", Class: "ship-web", Runways: []takeover.Runway{{Name: "web", Repository: "acme/web"}}}); err != nil {
			t.Fatal(err)
		}
		const commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		if _, err := st.Append(ctx, "task/acme/change", eventstore.NoStream, "daemon",
			tower.Dispatched{Org: "acme", Project: "web", Class: "ship-web"},
			tower.PilotExited{Exit: tower.ExitDone, PR: 10, Branch: "change", Commit: commit}); err != nil {
			t.Fatal(err)
		}
	})
	code, out, stderr := lucy("handback", "--socket", sock, "acme", "ship-web")
	want := "handed_back: acme/ship-web\nflights[1]{flight,state,branch,pushed_head,pull_request,unpushed_slots}:\n" +
		"  change,grounded,change,aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa,https://github.com/acme/web/pull/10,\n"
	if code != 0 || out != want || stderr != "" {
		t.Fatalf("human table: %d %q %q", code, out, stderr)
	}
	code, out, stderr = lucy("handback", "acme", "ship-web", "--socket", sock, "--json")
	want = `{"org":"acme","class":"ship-web","flights":[{"flight":"change","state":"grounded","branch":"change","pushed_head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","pull_request":"https://github.com/acme/web/pull/10","unpushed_slots":[]}]}` + "\n"
	if code != 0 || out != want || stderr != "" {
		t.Fatalf("JSON table: %d %q %q", code, out, stderr)
	}
	if code, out, stderr := lucy("handback", "acme", "never-held", "--socket", sock); code != 1 || out != "" ||
		!strings.Contains(stderr, "never held this class") {
		t.Fatalf("never held: %d %q %q", code, out, stderr)
	}
}
