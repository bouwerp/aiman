//go:build acceptance_p8

// Acceptance tests for intel-feed P8 (docs/specs/intel-feed.md §8). Do not edit: the piece's child must make them pass.

package feeddb_test

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/bouwerp/aiman/internal/feeddb"
)

// An older feed.db with mutes and floor loses both tables when the
// collector opens it.
func TestFeedDBMutesAndFloorDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feed.db")
	w, err := feeddb.OpenWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS mutes(scope TEXT NOT NULL, key TEXT NOT NULL, until INTEGER NOT NULL, PRIMARY KEY(scope, key))`,
		`CREATE TABLE IF NOT EXISTS floor(id INTEGER PRIMARY KEY CHECK(id = 1), min_event_id INTEGER NOT NULL)`,
		`INSERT INTO floor(id, min_event_id) VALUES (1, 7)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	w, err = feeddb.OpenWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	r, err := feeddb.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	rows, err := r.DB().Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	tables := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables[n] = true
	}
	for _, gone := range []string{"mutes", "floor"} {
		if tables[gone] {
			t.Errorf("table %s still exists", gone)
		}
	}
	if !tables["events"] || !tables["cursors"] {
		t.Errorf("tables %v, want events and cursors kept", tables)
	}
}

func TestFeedDBMuteMethodsRemoved(t *testing.T) {
	for typ, names := range map[reflect.Type][]string{
		reflect.TypeOf(&feeddb.Writer{}): {"Mutes", "SetFloor"},
		reflect.TypeOf(&feeddb.Reader{}): {"Mutes"},
	} {
		for _, n := range names {
			if _, ok := typ.MethodByName(n); ok {
				t.Errorf("%s still has %s", typ, n)
			}
		}
	}
}
