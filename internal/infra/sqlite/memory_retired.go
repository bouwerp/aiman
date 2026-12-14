package sqlite

import "database/sql"

// retiredMemoryTables held the retired memory engine's retain queue, cursors,
// banks, handover memory jobs and import marks (docs/specs/memory-notes.md
// section 17.1). Notes keep their own tables.
var retiredMemoryTables = []string{"memory_retain_queue", "memory_cursors", "memory_banks", "memory_jobs", "memory_imported"}

// dropMemoryEngineTables drops the retired tables an older database still has.
func dropMemoryEngineTables(db *sql.DB) error {
	for _, t := range retiredMemoryTables {
		if _, err := db.Exec(`DROP TABLE IF EXISTS ` + t); err != nil {
			return err
		}
	}
	return nil
}
