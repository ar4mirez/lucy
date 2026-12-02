package eventstore

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// Opening a snapshot that is not there fails and creates nothing: not the file, and not the file a
// path cut short at a ? or # would name.
func TestOpenSnapshotOfAMissingFileCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"gone.db", "lucy?old.db", "a#b.db", "50%.db"} {
		path := filepath.Join(dir, name)
		if _, err := OpenSnapshot(path); err == nil {
			t.Errorf("%s: opened a missing snapshot", name)
		}
		db, err := sql.Open("sqlite", snapshotDSN(path))
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Ping(); err == nil {
			t.Errorf("%s: a read-only open of a missing file succeeded", name)
		}
		_ = db.Close()
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("created %v %v", entries, err)
	}
}
