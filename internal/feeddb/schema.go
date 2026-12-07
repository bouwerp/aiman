package feeddb

import (
	"context"
	"database/sql"
	"fmt"
)

// baseSchema is the tables every version of the file has. A fresh file gets
// the v2 columns through migrate's ALTERs like an old one does.
const baseSchema = `
CREATE TABLE IF NOT EXISTS events(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  source TEXT NOT NULL, external_id TEXT NOT NULL,
  at INTEGER NOT NULL, actor TEXT NOT NULL, actor_name TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL, url TEXT NOT NULL DEFAULT '',
  thread_key TEXT NOT NULL, class TEXT NOT NULL, urgent INTEGER NOT NULL DEFAULT 0,
  own INTEGER NOT NULL DEFAULT 0, enrichment TEXT NOT NULL DEFAULT '', channel TEXT NOT NULL DEFAULT '',
  stored_at INTEGER NOT NULL,
  UNIQUE(source, external_id));
CREATE INDEX IF NOT EXISTS events_thread ON events(thread_key, id);
CREATE TABLE IF NOT EXISTS cursors(source TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL, PRIMARY KEY(source, key));
CREATE TABLE IF NOT EXISTS health(source TEXT PRIMARY KEY, last_poll INTEGER, last_ok INTEGER, error TEXT NOT NULL DEFAULT '', calls INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS mutes(scope TEXT NOT NULL, key TEXT NOT NULL, until INTEGER NOT NULL, action_id INTEGER NOT NULL, PRIMARY KEY(scope, key));
CREATE TABLE IF NOT EXISTS floor(id INTEGER PRIMARY KEY CHECK(id = 1), min_event_id INTEGER NOT NULL);
`

// legacySubSQL maps a pre-subscription source to its subscription id.
const legacySubSQL = `CASE source WHEN 'aiman' THEN 'aiman/local' WHEN 'slack' THEN 'slack/main'
  WHEN 'github' THEN 'github/notifications' ELSE source END`

const legacyAccountSQL = `CASE source WHEN 'aiman' THEN 'local' WHEN 'slack' THEN 'main'
  WHEN 'github' THEN 'github.com' ELSE '' END`

// LegacySub is the subscription id and account an event of one of the three
// pre-subscription sources belongs to, the same mapping the migration applies
// to old rows. Any other kind maps to itself and no account.
func LegacySub(kind string) (sub, account string) {
	switch kind {
	case "aiman":
		return "aiman/local", "local"
	case "slack":
		return "slack/main", "main"
	case "github":
		return "github/notifications", "github.com"
	}
	return kind, ""
}

const v2Schema = `
CREATE INDEX IF NOT EXISTS events_sub ON events(sub, id);
CREATE INDEX IF NOT EXISTS events_at ON events(at);
CREATE VIRTUAL TABLE IF NOT EXISTS events_fts USING fts5(
  title, body, actor_name, enrichment, content='events', content_rowid='id', tokenize='unicode61');
CREATE TRIGGER IF NOT EXISTS events_ai AFTER INSERT ON events BEGIN
  INSERT INTO events_fts(rowid, title, body, actor_name, enrichment) VALUES (new.id, new.title, new.body, new.actor_name, new.enrichment);
END;
CREATE TRIGGER IF NOT EXISTS events_ad AFTER DELETE ON events BEGIN
  INSERT INTO events_fts(events_fts, rowid, title, body, actor_name, enrichment) VALUES ('delete', old.id, old.title, old.body, old.actor_name, old.enrichment);
END;
CREATE TRIGGER IF NOT EXISTS events_au AFTER UPDATE ON events BEGIN
  INSERT INTO events_fts(events_fts, rowid, title, body, actor_name, enrichment) VALUES ('delete', old.id, old.title, old.body, old.actor_name, old.enrichment);
  INSERT INTO events_fts(rowid, title, body, actor_name, enrichment) VALUES (new.id, new.title, new.body, new.actor_name, new.enrichment);
END;
CREATE TABLE IF NOT EXISTS entities(
  event_id INTEGER NOT NULL, kind TEXT NOT NULL, value TEXT NOT NULL,
  PRIMARY KEY(event_id, kind, value));
CREATE INDEX IF NOT EXISTS entities_kv ON entities(kind, value, event_id);
CREATE TABLE IF NOT EXISTS documents(
  event_id INTEGER PRIMARY KEY, mime TEXT NOT NULL, text TEXT NOT NULL,
  bytes INTEGER NOT NULL, truncated INTEGER NOT NULL DEFAULT 0);
CREATE VIRTUAL TABLE IF NOT EXISTS documents_fts USING fts5(
  text, content='documents', content_rowid='event_id', tokenize='unicode61');
CREATE TRIGGER IF NOT EXISTS documents_ai AFTER INSERT ON documents BEGIN
  INSERT INTO documents_fts(rowid, text) VALUES (new.event_id, new.text);
END;
CREATE TRIGGER IF NOT EXISTS documents_ad AFTER DELETE ON documents BEGIN
  INSERT INTO documents_fts(documents_fts, rowid, text) VALUES ('delete', old.event_id, old.text);
END;
CREATE TABLE IF NOT EXISTS insights(
  id INTEGER PRIMARY KEY AUTOINCREMENT, topic TEXT NOT NULL, kind TEXT NOT NULL,
  grp TEXT NOT NULL DEFAULT '', version INTEGER NOT NULL, text TEXT NOT NULL,
  event_ids TEXT NOT NULL, at INTEGER NOT NULL, batch_id INTEGER NOT NULL DEFAULT 0,
  UNIQUE(topic, version));
CREATE INDEX IF NOT EXISTS insights_topic ON insights(topic, version);
CREATE INDEX IF NOT EXISTS insights_at ON insights(at);
CREATE VIRTUAL TABLE IF NOT EXISTS insights_fts USING fts5(
  topic, text, content='insights', content_rowid='id', tokenize='unicode61');
CREATE TRIGGER IF NOT EXISTS insights_ai AFTER INSERT ON insights BEGIN
  INSERT INTO insights_fts(rowid, topic, text) VALUES (new.id, new.topic, new.text);
END;
CREATE TRIGGER IF NOT EXISTS insights_ad AFTER DELETE ON insights BEGIN
  INSERT INTO insights_fts(insights_fts, rowid, topic, text) VALUES ('delete', old.id, old.topic, old.text);
END;
CREATE TABLE IF NOT EXISTS requests(
  id TEXT PRIMARY KEY, sub TEXT NOT NULL, op TEXT NOT NULL, state TEXT NOT NULL,
  result TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL, ended_at INTEGER);
`

// migrate brings any version of the file to v2 in one transaction: the base
// tables, the subscription columns (filling old rows from LegacySub's
// mapping), the health columns, the new tables and a rebuild of events_fts
// when it is new.
func migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, baseSchema); err != nil {
		return err
	}
	evCols, err := columns(ctx, tx, "events")
	if err != nil {
		return err
	}
	if !evCols["sub"] {
		stmts := []string{
			`ALTER TABLE events ADD COLUMN sub TEXT NOT NULL DEFAULT ''`,
			`UPDATE events SET sub = ` + legacySubSQL + ` WHERE sub = ''`,
			`UPDATE cursors SET source = ` + legacySubSQL + ` WHERE source IN ('aiman','slack','github')`,
			`UPDATE health SET source = ` + legacySubSQL + ` WHERE source IN ('aiman','slack','github')`,
		}
		if err := execAll(ctx, tx, stmts); err != nil {
			return err
		}
	}
	if !evCols["account"] {
		stmts := []string{
			`ALTER TABLE events ADD COLUMN account TEXT NOT NULL DEFAULT ''`,
			`UPDATE events SET account = ` + legacyAccountSQL + ` WHERE account = ''`,
		}
		if err := execAll(ctx, tx, stmts); err != nil {
			return err
		}
	}
	hCols, err := columns(ctx, tx, "health")
	if err != nil {
		return err
	}
	for _, c := range []struct{ name, def string }{
		{"state", "TEXT NOT NULL DEFAULT ''"},
		{"detail", "TEXT NOT NULL DEFAULT ''"},
		{"fails", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if hCols[c.name] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE health ADD COLUMN `+c.name+` `+c.def); err != nil {
			return err
		}
	}
	var hadFTS int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'events_fts'`).Scan(&hadFTS); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, v2Schema); err != nil {
		return err
	}
	if hadFTS == 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO events_fts(events_fts) VALUES('rebuild')`); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func execAll(ctx context.Context, tx *sql.Tx, stmts []string) error {
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}

func columns(ctx context.Context, tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}
