package takeover_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ar4mirez/lucy/internal/bench"
	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/shadow"
	"github.com/ar4mirez/lucy/internal/takeover"
)

// The oracle is D17's takeover record: one record per org and class, event-sourced, whose
// projection a rebuild from the log gives back unchanged; a takeover is refused, with every
// failing check listed, when the org is unknown, the shape is not ship, the class is held, the
// shadow class is blocked, the bench gate is shut or has no cases, the org has no Sandbox binding
// that opens, or a Runway is unknown, names no repository, sets a stricter posture or has no
// required checks; and taking a suspended or handed-back class again checks the evidence again.

var ctx = context.Background()

const (
	org   = "acme"
	class = "ship-lucy"
	sha1  = "1111111111111111111111111111111111111111"
	sha2  = "2222222222222222222222222222222222222222"
)

func openStore(t *testing.T, dir string) *eventstore.Store {
	t.Helper()
	reg, err := eventstore.NewRegistry(append(append(takeover.Payloads(), shadow.Payloads()...), bench.Payloads()...)...)
	if err != nil {
		t.Fatal(err)
	}
	s, err := eventstore.Open(ctx, filepath.Join(dir, "events.db"), eventstore.Options{Registry: reg, SnapshotDir: dir,
		Projectors: []eventstore.Projector{takeover.Projector{}, shadow.Projector{}, bench.Projector{}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { // the store refuses a directory others can read
		t.Fatal(err)
	}
	return dir
}

// world is the evidence a takeover reads: the store's shadow and bench records, and the daemon's
// config, Sandbox binding and forge, each settable.
type world struct {
	store    *eventstore.Store
	known    bool
	runways  map[string]takeover.RunwayConfig
	sandbox  bool
	checks   []string
	checkErr error
	hostRuns []string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	s := openStore(t, newDir(t))
	t.Cleanup(func() { _ = s.Close() })
	return &world{store: s, known: true, sandbox: true, checks: []string{"lint", "ci", "ci"},
		runways: map[string]takeover.RunwayConfig{"lucy": {Repository: "ar4mirez/lucy", Remote: "https://github.com/ar4mirez/lucy.git",
			Branch: "main", Posture: "owner"}}}
}

func (w *world) sources() takeover.Sources {
	return takeover.Sources{Store: w.store,
		Known: func(o string) bool { return w.known && o == org },
		Runway: func(o, name string) (takeover.RunwayConfig, bool) {
			rw, ok := w.runways[name]
			return rw, ok && o == org
		},
		Sandbox: func(o string) (takeover.SandboxEvidence, bool) {
			return takeover.SandboxEvidence{Binding: "acme/AdapterBinding/berth", Type: "berth"}, w.sandbox && o == org
		},
		RequiredChecks: func(_ context.Context, o string, rw takeover.Runway) ([]string, error) {
			if o != org || rw.Remote == "" || rw.Branch == "" {
				return nil, errors.New("asked for the wrong Runway")
			}
			return w.checks, w.checkErr
		},
		HostRuns: func(context.Context) ([]string, error) { return w.hostRuns, nil },
	}
}

// shadowTask records a task of the class, replayed with verdict ("" leaves it not replayed).
func (w *world) shadowTask(t *testing.T, id, verdict string) {
	t.Helper()
	task := shadow.Task{Org: org, ID: id, Class: class, Goal: "g", Repository: "lucy", Posture: "owner",
		Actions: []shadow.Action{{Action: "dispatched"}}}
	evs := []eventstore.Payload{shadow.Imported{Task: task, Digest: shadow.Digest(task)}}
	if verdict != "" {
		evs = append(evs, shadow.Replayed{Task: id, Digest: shadow.Digest(task), Engine: shadow.Engine, Verdict: verdict})
	}
	if _, err := w.store.Append(ctx, shadow.Stream(org), eventstore.AnyVersion, "owner", evs...); err != nil {
		t.Fatal(err)
	}
}

// benchCases records n cases of the class, each with a blocking catch lucy caught.
func (w *world) benchCases(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		id := "c" + string(rune('a'+i))
		c := bench.Case{Org: org, ID: id, Class: class, Runway: "lucy", Base: sha1, Head: sha2,
			Catches: []bench.Catch{{File: "a.go", Line: 10, Severity: "error", Title: "t", Blocking: true, Key: "issue"}},
			Adjudications: []bench.Adjudication{{Head: sha2, CatchKey: "issue", ReviewSeq: 1, Finding: 1,
				Verdict: bench.SameIssue, Reason: "Same synthetic contract and failure."}}}
		r := bench.Replayed{Case: id, Digest: bench.ReplayDigest(c), Engine: bench.Engine, ReviewSeq: 1,
			Findings: []bench.Finding{{Severity: "blocker", File: "a.go", Line: 11, Title: "t"}}}
		if _, err := w.store.Append(ctx, bench.Stream(org), eventstore.AnyVersion, "owner", bench.Imported{Case: c, Digest: bench.Digest(c)}, r); err != nil {
			t.Fatal(err)
		}
	}
}

// evidenced is a world where every check passes.
func evidenced(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.shadowTask(t, "t-1", shadow.Matching)
	w.shadowTask(t, "t-2", shadow.Stricter)
	w.benchCases(t, 3)
	return w
}

func request() takeover.Request {
	return takeover.Request{Org: org, Class: class, Shape: takeover.ShapeShip, Posture: "owner", Runways: []string{"lucy"}, Reason: "the shadow and bench agree"}
}

func checksOf(rs []takeover.Refusal) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Check+"/"+r.Runway)
	}
	return out
}

func TestTakeRecordsTheEvidence(t *testing.T) {
	w := evidenced(t)
	rec, refused, err := takeover.Take(ctx, w.sources(), "local/uid/1000", request())
	if err != nil || len(refused) != 0 {
		t.Fatalf("take: %v %+v", err, refused)
	}
	want := takeover.Taken{Org: org, Class: class, Shape: "ship", Posture: "owner", Reason: "the shadow and bench agree",
		Runways: []takeover.Runway{{Name: "lucy", Repository: "ar4mirez/lucy", Remote: "https://github.com/ar4mirez/lucy.git", Branch: "main",
			Posture: "owner", RequiredChecks: []string{"ci", "lint"}}},
		Evidence: takeover.Evidence{
			Shadow:  takeover.ShadowEvidence{Tasks: 2, Matching: 1, Stricter: 1, Verdict: shadow.Stricter},
			Bench:   takeover.BenchEvidence{Cases: 3, Blocking: 3, Caught: 3, CaughtPercent: 100, MinCaught: 3, Open: true},
			Sandbox: takeover.SandboxEvidence{Binding: "acme/AdapterBinding/berth", Type: "berth"}}}
	if !reflect.DeepEqual(rec.Taken, want) {
		t.Fatalf("recorded\n%+v\nwant\n%+v", rec.Taken, want)
	}
	if rec.State != takeover.Held || rec.Why != "" || rec.TakenBy != "local/uid/1000" || rec.TakenAt.IsZero() || rec.TakenSeq == 0 ||
		rec.ChangedSeq != rec.TakenSeq || rec.ChangedBy != rec.TakenBy || !rec.ChangedAt.Equal(rec.TakenAt) {
		t.Fatalf("record %+v", rec)
	}
	evs, err := w.store.ReadStream(ctx, takeover.Stream(org, class), 0, 10)
	if err != nil || len(evs) != 1 || evs[0].Type != "takeover.taken" || evs[0].Actor != "local/uid/1000" {
		t.Fatalf("the stream: %+v %v", evs, err)
	}
	if list, err := takeover.List(ctx, w.store, ""); err != nil || len(list) != 1 || !reflect.DeepEqual(list[0], rec) {
		t.Fatalf("list %+v %v", list, err)
	}
	if list, err := takeover.List(ctx, w.store, "other"); err != nil || len(list) != 0 {
		t.Fatalf("another org's list %+v %v", list, err)
	}
}

func TestEachRefusalAloneAndAllTogether(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, w *world, r *takeover.Request)
		want   []string
		why    string
	}{
		"unknown org":   {func(_ *testing.T, w *world, _ *takeover.Request) { w.known = false }, []string{"org/"}, "no admitted Airspace"},
		"research":      {func(_ *testing.T, _ *world, r *takeover.Request) { r.Shape = takeover.ShapeResearch }, []string{"shape/"}, "a research flight pushes nothing"},
		"holder":        {func(_ *testing.T, _ *world, r *takeover.Request) { r.Shape = takeover.ShapeHold }, []string{"shape/"}, "holder class (bot pull requests)"},
		"shadow looser": {func(t *testing.T, w *world, _ *takeover.Request) { w.shadowTask(t, "t-3", shadow.Looser) }, []string{"shadow/"}, "1 looser, 0 not replayed, 0 whose replay failed"},
		"shadow unreplayed": {func(t *testing.T, w *world, _ *takeover.Request) { w.shadowTask(t, "t-3", "") },
			[]string{"shadow/"}, "0 looser, 1 not replayed"},
		"bench shut": {nil, []string{"bench/"}, "the bench gate is shut: 2 correctness blockers caught, fewer than the 3 required"},
		"a host run is live": {func(_ *testing.T, w *world, _ *takeover.Request) { w.hostRuns = []string{"fixture#1"} }, []string{"host/"},
			"runs are live on the host (fixture#1)"},
		"no Sandbox binding": {func(_ *testing.T, w *world, _ *takeover.Request) { w.sandbox = false }, []string{"sandbox/"}, "no Sandbox binding that opens"},
		"unknown Runway":     {func(_ *testing.T, _ *world, r *takeover.Request) { r.Runways = []string{"lucy", "web"} }, []string{"runway/web"}, "no Runway web"},
		"no repository": {func(_ *testing.T, w *world, _ *takeover.Request) {
			w.runways["lucy"] = takeover.RunwayConfig{Branch: "main", Posture: "owner"}
		}, []string{"repository/lucy"}, "names no repository"},
		"remote does not resolve": {func(_ *testing.T, w *world, _ *takeover.Request) {
			rw := w.runways["lucy"]
			rw.Remote, rw.RemoteErr = "", errors.New("the repository is not owner/name")
			w.runways["lucy"] = rw
		}, []string{"repository/lucy"}, "remote does not resolve"},
		"looser posture": {func(_ *testing.T, _ *world, r *takeover.Request) { r.Posture = "green" }, []string{"posture/lucy"}, "the posture green is looser than the Runway's owner"},
		"unreadable posture": {func(_ *testing.T, w *world, _ *takeover.Request) {
			rw := w.runways["lucy"]
			rw.PostureErr = errors.New("no level 9")
			w.runways["lucy"] = rw
		}, []string{"posture/lucy"}, "no level 9"},
		"no required checks": {func(_ *testing.T, w *world, _ *takeover.Request) { w.checks = nil }, []string{"required_checks/lucy"}, "reports no required checks on main"},
		"a stub forge": {func(_ *testing.T, w *world, _ *takeover.Request) {
			w.checks, w.checkErr = nil, errors.New("the org has no forge route")
		},
			[]string{"required_checks/lucy"}, "the org has no forge route"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.shadowTask(t, "t-1", shadow.Matching)
			w.benchCases(t, 3)
			if name == "bench shut" {
				w = newWorld(t)
				w.shadowTask(t, "t-1", shadow.Matching)
				w.benchCases(t, 2)
			}
			r := request()
			if c.change != nil {
				c.change(t, w, &r)
			}
			rec, refused, err := takeover.Take(ctx, w.sources(), "owner", r)
			if err != nil || !slices.Equal(checksOf(refused), c.want) || !strings.Contains(refused[0].Why, c.why) || rec.TakenSeq != 0 {
				t.Fatalf("got %v %+v %+v, want %v with %q", err, refused, rec, c.want, c.why)
			}
			if list, err := takeover.List(ctx, w.store, ""); err != nil || len(list) != 0 {
				t.Fatalf("a refusal recorded something: %+v %v", list, err)
			}
		})
	}
	t.Run("no shadow task and no bench case", func(t *testing.T) {
		w := newWorld(t)
		_, refused, err := takeover.Take(ctx, w.sources(), "owner", request())
		if err != nil || !slices.Equal(checksOf(refused), []string{"shadow/", "bench/"}) ||
			!strings.Contains(refused[0].Why, "shadow mode holds no task of the class") || !strings.Contains(refused[1].Why, "the bench gate has no cases") {
			t.Fatalf("%+v %v", refused, err)
		}
	})
	t.Run("all together", func(t *testing.T) {
		w := newWorld(t)
		w.shadowTask(t, "t-1", shadow.Looser)
		w.benchCases(t, 1)
		w.known, w.sandbox, w.checks = false, false, nil
		w.runways["fixture"] = takeover.RunwayConfig{Branch: "main"}
		w.runways["strict"] = takeover.RunwayConfig{Repository: "ar4mirez/strict", Remote: "https://github.com/ar4mirez/strict.git", Branch: "main", Posture: "client"}
		r := request()
		r.Shape, r.Posture, r.Runways = takeover.ShapeResearch, "green", []string{"lucy", "gone", "fixture", "strict"}
		_, refused, err := takeover.Take(ctx, w.sources(), "owner", r)
		want := []string{"org/", "shape/", "shadow/", "bench/", "sandbox/", "posture/lucy", "required_checks/lucy", "runway/gone",
			"repository/fixture", "posture/strict", "required_checks/strict"}
		if err != nil || !slices.Equal(checksOf(refused), want) {
			t.Fatalf("got %v %v\nwant %v", checksOf(refused), err, want)
		}
	})
	t.Run("held", func(t *testing.T) {
		w := evidenced(t)
		if _, refused, err := takeover.Take(ctx, w.sources(), "owner", request()); err != nil || len(refused) != 0 {
			t.Fatalf("first: %+v %v", refused, err)
		}
		_, refused, err := takeover.Take(ctx, w.sources(), "owner", request())
		if err != nil || !slices.Equal(checksOf(refused), []string{"held/"}) || !strings.Contains(refused[0].Why, "lucy holds the class already") {
			t.Fatalf("again: %+v %v", refused, err)
		}
	})
}

func TestRetakeChecksTheEvidenceAgain(t *testing.T) {
	w := evidenced(t)
	first, _, err := takeover.Take(ctx, w.sources(), "owner", request())
	if err != nil {
		t.Fatal(err)
	}
	stream := takeover.Stream(org, class)
	if _, err := w.store.Append(ctx, stream, eventstore.AnyVersion, "daemon", takeover.SuspendedEvent{Why: "the bench gate shut"}); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := takeover.Get(ctx, w.store, org, class)
	if err != nil || !ok || rec.State != takeover.Suspended || rec.Why != "the bench gate shut" || rec.ChangedBy != "daemon" ||
		rec.TakenSeq != first.TakenSeq || rec.ChangedSeq <= first.TakenSeq {
		t.Fatalf("suspended %+v %v", rec, err)
	}
	// Suspended, the class is taken again only on evidence checked again.
	w.sandbox = false
	if _, refused, err := takeover.Take(ctx, w.sources(), "owner", request()); err != nil || !slices.Equal(checksOf(refused), []string{"sandbox/"}) {
		t.Fatalf("a suspended class with no Sandbox binding: %+v %v", refused, err)
	}
	w.sandbox = true
	second, refused, err := takeover.Take(ctx, w.sources(), "local/uid/1000", request())
	if err != nil || len(refused) != 0 || second.State != takeover.Held || second.Why != "" || second.TakenSeq <= rec.ChangedSeq || second.TakenBy != "local/uid/1000" {
		t.Fatalf("taken again: %+v %+v %v", second, refused, err)
	}
	if _, err := w.store.Append(ctx, stream, eventstore.AnyVersion, "local/uid/1000", takeover.HandedBackEvent{Reason: "done"}); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := takeover.Get(ctx, w.store, org, class); rec.State != takeover.HandedBack || rec.Why != "done" {
		t.Fatalf("handed back %+v", rec)
	}
	// A suspension after a handback changes nothing: only a held class is suspended.
	if _, err := w.store.Append(ctx, stream, eventstore.AnyVersion, "daemon", takeover.SuspendedEvent{Why: "late"}); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := takeover.Get(ctx, w.store, org, class); rec.State != takeover.HandedBack || rec.Why != "done" {
		t.Fatalf("suspended after a handback %+v", rec)
	}
	// Retaking is refused while grounding is incomplete.
	if _, refused, err := takeover.Take(ctx, w.sources(), "owner", request()); err != nil || !slices.Equal(checksOf(refused), []string{"held/"}) {
		t.Fatalf("a handback still grounding: %+v %v", refused, err)
	}
	rec, _, err = takeover.Get(ctx, w.store, org, class)
	if err != nil {
		t.Fatal(err)
	}
	if err := takeover.CompleteHandback(ctx, w.store, rec, nil); err != nil {
		t.Fatal(err)
	}
	// Handed back, the class is taken again only on evidence checked again.
	w.checks = nil
	if _, refused, err := takeover.Take(ctx, w.sources(), "owner", request()); err != nil || !slices.Equal(checksOf(refused), []string{"required_checks/lucy"}) {
		t.Fatalf("a handed-back class with no required checks: %+v %v", refused, err)
	}
	w.checks = []string{"ci"}
	third, refused, err := takeover.Take(ctx, w.sources(), "owner", request())
	if err != nil || len(refused) != 0 || third.State != takeover.Held || third.Runways[0].RequiredChecks[0] != "ci" || len(third.Runways[0].RequiredChecks) != 1 {
		t.Fatalf("taken a third time: %+v %+v %v", third, refused, err)
	}
}

func TestTheProjectionIsRebuiltFromTheLog(t *testing.T) {
	dir := newDir(t)
	s := openStore(t, dir)
	w := &world{store: s, known: true, sandbox: true, checks: []string{"ci"},
		runways: map[string]takeover.RunwayConfig{"lucy": {Repository: "ar4mirez/lucy", Remote: "https://github.com/ar4mirez/lucy.git", Branch: "main"}}}
	w.shadowTask(t, "t-1", shadow.Matching)
	w.benchCases(t, 3)
	if _, _, err := takeover.Take(ctx, w.sources(), "owner", request()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, takeover.Stream(org, class), eventstore.AnyVersion, "daemon", takeover.SuspendedEvent{Why: "regressed"}); err != nil {
		t.Fatal(err)
	}
	other := request()
	other.Class = "docs"
	if _, err := s.Append(ctx, takeover.Stream(org, "docs"), eventstore.AnyVersion, "owner", takeover.Taken{Org: org, Class: "docs", Shape: "ship",
		Posture: "owner", Runways: []takeover.Runway{}, Reason: other.Reason}, takeover.HandedBackEvent{}); err != nil {
		t.Fatal(err)
	}
	before, err := takeover.List(ctx, s, "")
	if err != nil || len(before) != 2 || before[0].Class != "docs" || before[0].State != takeover.HandedBack || before[1].State != takeover.Suspended {
		t.Fatalf("before %+v %v", before, err)
	}
	if err := s.Rebuild(ctx, "takeover"); err != nil {
		t.Fatal(err)
	}
	if after, err := takeover.List(ctx, s, ""); err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("rebuilt\n%+v\nwant\n%+v\n%v", after, before, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Restarted, the store gives the same projection.
	s = openStore(t, dir)
	defer s.Close()
	if after, err := takeover.List(ctx, s, ""); err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("reopened\n%+v\nwant\n%+v\n%v", after, before, err)
	}
}
