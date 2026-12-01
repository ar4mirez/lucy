package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ar4mirez/lucy/internal/api"
	"github.com/ar4mirez/lucy/internal/daemon"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/shadow"
)

// The oracle is LUCY-RUN-012 and docs/tech/shadow.md: lucy shadow import checks the whole file
// before importing anything, records each task of an admitted org once, and lucy shadow ls lists
// them by org, class and task. The file is a fixture; nothing is fetched.
func TestShadowImport(t *testing.T) {
	sock := startDaemonWith(t, func(db string) {
		res := filepath.Join(filepath.Dir(filepath.Dir(db)), "config", "lucy", "resources")
		if err := os.MkdirAll(res, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(res, "airspace.yaml"), []byte("apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	fixture := filepath.Join("..", "..", "internal", "shadow", "testdata", "tasks.jsonl")
	if code, out, errOut := lucy("shadow", "ls", "--socket", sock); code != 0 || out != "tasks[0]: none\n" {
		t.Fatalf("ls before: %d %q %q", code, out, errOut)
	}
	if code, out, errOut := lucy("shadow", "import", "--socket", sock, fixture); code != 0 || !strings.HasPrefix(out, "imported: 2\nunchanged: 0\nverdicts: matching 2, stricter 0, different 0, looser 0\n") {
		t.Fatalf("import: %d %q %q", code, out, errOut)
	}
	if code, out, _ := lucy("shadow", "import", "--socket", sock, fixture); code != 0 || !strings.HasPrefix(out, "imported: 0\nunchanged: 2\nverdicts: matching 2,") {
		t.Fatalf("import again: %d %q", code, out)
	}
	code, out, _ := lucy("shadow", "ls", "--socket", sock, "--org", "acme")
	if code != 0 || out != "tasks[2]{org,class,task,posture,actions}:\n  acme,bugfix,t-1,green,5\n  acme,docs,t-2,owner,3\n" {
		t.Fatalf("ls: %d %q", code, out)
	}

	// Each recorded task was replayed through lucy's Tower in simulation and compared.
	code, out, _ = lucy("shadow", "report", "--socket", sock, "--tasks")
	if code != 0 || !strings.Contains(out, "classes[2]{org,class,tasks,matching,stricter,different,looser,not_replayed,failed,verdict,takeover_blocked}:\n"+
		"  acme,bugfix,1,1,0,0,0,0,0,matching,false\n  acme,docs,1,1,0,0,0,0,0,matching,false\n") ||
		!strings.Contains(out, "  acme,bugfix,t-1,matching,question 1,answered by the owner,asked the owner,matching\n") ||
		!strings.Contains(out, "  acme,bugfix,t-1,matching,end,merged,merged,matching\n") {
		t.Fatalf("report: %d %q", code, out)
	}
	if code, out, _ := lucy("shadow", "replay", "--socket", sock); code != 0 || out != "replayed: 0\n" {
		t.Fatalf("replay with every task replayed: %d %q", code, out)
	}

	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// A refused line refuses the whole file, before anything is sent.
	bad := write("bad.jsonl", string(data)+`{"v":1,"type":"task","org":"acme","task":"t-3","class":"docs","goal":"g","repository":"web","posture":"owner"}`+"\n"+
		`{"v":1,"type":"action","task":"t-3","at":"2026-11-22T00:00:00Z","action":"dispatched","diff":"+x"}`+"\n")
	if code, out, errOut := lucy("shadow", "import", "--socket", sock, bad); code != 1 || out != "" || !strings.Contains(errOut, "line 13") || !strings.Contains(errOut, "nothing was imported") {
		t.Fatalf("a refused file: %d %q %q", code, out, errOut)
	}
	// Another org's tasks are refused by the daemon.
	other := write("other.jsonl", strings.ReplaceAll(string(data), `"acme"`, `"beta"`))
	if code, out, errOut := lucy("shadow", "import", "--socket", sock, other); code != 1 || !strings.Contains(errOut, "no admitted Airspace") || !strings.Contains(out, "imported: 0") {
		t.Fatalf("another org: %d %q %q", code, out, errOut)
	}
	// A task id reused with other contents is refused.
	changed := write("changed.jsonl", strings.Replace(string(data), "fix the login page", "fix the sign-up page", 1))
	if code, _, errOut := lucy("shadow", "import", "--socket", sock, changed); code != 1 || !strings.Contains(errOut, "imported before with other contents") {
		t.Fatalf("changed: %d %q", code, errOut)
	}
	// A daemon refusal mid-file stops the import there: the tasks before it stay recorded, and the
	// error says so.
	mixed := write("mixed.jsonl", strings.ReplaceAll(strings.ReplaceAll(string(data), `"t-1"`, `"t-5"`), `"t-2"`, `"t-6"`)+
		strings.ReplaceAll(strings.ReplaceAll(string(data), `"acme"`, `"beta"`), `"t-1"`, `"t-7"`))
	code, out, errOut := lucy("shadow", "import", "--socket", sock, mixed)
	if code != 1 || !strings.Contains(out, "imported: 2\n") || !strings.Contains(out, "stopped_at: task t-7 (3 of 4)") ||
		!strings.Contains(errOut, "no admitted Airspace") || !strings.Contains(errOut, "the 2 tasks before it stay recorded") {
		t.Fatalf("a refusal mid-file: %d %q %q", code, out, errOut)
	}
	if code, out, _ := lucy("shadow", "ls", "--socket", sock); code != 0 || !strings.HasPrefix(out, "tasks[4]") {
		t.Fatalf("ls after a refusal mid-file: %d %q", code, out)
	}
	if code, out, _ := lucy("shadow", "ls", "--socket", sock, "--org", "beta"); code != 0 || out != "tasks[0]: none\n" {
		t.Fatalf("ls after: %d %q", code, out)
	}
}

// A backlog of tasks no replay covers, larger than one shadow.replay batch, is finished by one
// lucy shadow replay, which calls again while tasks remain. The tasks are synthetic, recorded
// before the daemon starts by a recorder that replays nothing.
func TestShadowReplayFinishesABacklog(t *testing.T) {
	const backlog = shadow.ReplayBatch + 5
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
		rec := &shadow.Recorder{Store: st, Known: func(org string) bool { return org == "acme" }}
		at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
		for i := range backlog {
			task := shadow.Task{Org: "acme", ID: fmt.Sprintf("t-%d", i), Class: "bugfix", Goal: "fix the login page", Repository: "web", Posture: "green",
				Actions: []shadow.Action{{At: at, Action: shadow.ActDispatched}, {At: at.Add(time.Hour), Action: shadow.ActPROpened, Checks: "passing"},
					{At: at.Add(2 * time.Hour), Action: shadow.ActMerged}}}
			if _, err := rec.Import(ctx, "owner", task); err != nil {
				t.Fatal(err)
			}
		}
	})
	if code, out, errOut := lucy("shadow", "replay", "--socket", sock); code != 0 || out != fmt.Sprintf("replayed: %d\n", backlog) {
		t.Fatalf("replay: %d %q %q", code, out, errOut)
	}
	code, out, _ := lucy("shadow", "report", "--socket", sock)
	if code != 0 || out != fmt.Sprintf("classes[1]{org,class,tasks,matching,stricter,different,looser,not_replayed,failed,verdict,takeover_blocked}:\n  acme,bugfix,%d,%d,0,0,0,0,0,matching,false\n", backlog, backlog) {
		t.Fatalf("report: %d %q", code, out)
	}
}

// A task whose replay fails as it is imported stays recorded, and the import (exit 0) lists it
// with its reason and points to --retry-failed, the one replay that tries a recorded failure
// again. The replay directory is made unusable once the daemon is up, so every replay fails.
func TestShadowImportListsFailedReplays(t *testing.T) {
	sock := startDaemonWith(t, func(db string) {
		res := filepath.Join(filepath.Dir(filepath.Dir(db)), "config", "lucy", "resources")
		if err := os.MkdirAll(res, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(res, "airspace.yaml"), []byte("apiVersion: lucy/v1alpha1\nkind: Airspace\nmetadata: { name: acme, namespace: acme }\nspec: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	replays := filepath.Join(filepath.Dir(filepath.Dir(sock)), "data", "shadow-replay")
	if err := os.Remove(replays); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replays, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join("..", "..", "internal", "shadow", "testdata", "tasks.jsonl")
	code, out, errOut := lucy("shadow", "import", "--socket", sock, fixture)
	if code != 0 || !strings.HasPrefix(out, "imported: 2\nunchanged: 0\nverdicts: matching 0, stricter 0, different 0, looser 0\nnot_replayed[2]{org,task,recorded_as_failed,reason}:\n") ||
		!strings.Contains(out, ",true,the replay of task ") || !strings.Contains(errOut, "warning: 2 tasks are recorded but not replayed") ||
		!strings.Contains(errOut, "`lucy shadow replay --retry-failed` tries it again") || strings.Contains(errOut, "run `lucy shadow replay` to replay") {
		t.Fatalf("import: %d %q %q", code, out, errOut)
	}
	if code, out, _ := lucy("shadow", "replay", "--socket", sock); code != 0 || out != "replayed: 0\n" {
		t.Fatalf("plain replay skips the recorded failures: %d %q", code, out)
	}
	if code, out, _ := lucy("shadow", "replay", "--socket", sock, "--retry-failed"); code != 1 || !strings.Contains(out, "failed[2]") {
		t.Fatalf("retry: %d %q", code, out)
	}
}

// A lucy shadow replay stopped by an error prints no count on stdout, and its help names the
// command that continues: with --retry-failed, that is --retry-failed again, since plain replay
// skips the recorded failures not yet retried. A fake daemon answers status and one batch, then
// fails.
func TestShadowReplayInterruptedNamesTheCommandThatContinues(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		again string
	}{
		{nil, "run `lucy shadow replay` again"},
		{[]string{"--retry-failed"}, "run `lucy shadow replay --retry-failed` again"},
	} {
		sock := filepath.Join(shortTempDir(t), "s.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		replays := 0
		hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			res := `"error":{"code":-32603,"message":"the daemon stopped","data":{"kind":"internal"}}`
			switch {
			case req.Method == api.MethodStatus:
				res = `"result":{"event_head":41}`
			case req.Method == api.MethodShReplay && replays == 0:
				replays++
				res = `"result":{"replayed":20,"remaining":5}`
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,%s}`, req.ID, res)
		})}
		go hs.Serve(ln) //nolint:errcheck // closed below
		code, out, errOut := lucy(append([]string{"shadow", "replay", "--socket", sock}, tc.args...)...)
		hs.Close()
		if code != 1 || out != "" || !strings.Contains(errOut, "replayed_before_the_error: 20\n") || !strings.Contains(errOut, tc.again) {
			t.Errorf("%v: %d %q %q", tc.args, code, out, errOut)
		}
	}
}
