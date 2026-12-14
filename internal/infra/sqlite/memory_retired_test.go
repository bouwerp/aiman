package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestOpenDropsRetiredMemoryTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aiman.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range retiredMemoryTables {
		if _, err := db.Exec(`CREATE TABLE ` + name + `(id TEXT)`); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	r, err := NewRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	for _, name := range retiredMemoryTables {
		var n int
		if err := r.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("table %s still there", name)
		}
	}
}
