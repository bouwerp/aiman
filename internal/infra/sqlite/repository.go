package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/bouwerp/aiman/internal/domain"
)

type Repository struct {
	// db is the writer (one connection); rd is the bounded reader pool. Both
	// are open on the same file in WAL mode.
	db *sql.DB
	rd *sql.DB

	subMu sync.Mutex
	subs  []func(ChangeKind)

	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once

	// clearedOnOpen records the legacy session-scoped AWS profiles the open-time
	// migration removed, so callers can report them.
	clearedOnOpen []LegacyAWSProfileRef
}

// busyTimeout is how long a connection waits for another process to release a
// lock before giving up.
//
// Several processes share this file — the dashboard, `aiman serve`, the trigger
// daemon and any one-shot CLI call — and SQLite's default is to fail an
// otherwise fine statement immediately with "database is locked" the moment two
// of them overlap. Waiting is almost always the right answer for writes this
// small.
const busyTimeout = 5 * time.Second

// NewRepository opens the file in WAL mode with one writer connection and a
// bounded reader pool, creates or migrates the schema on the writer and starts
// the periodic checkpoint.
func NewRepository(dbPath string) (*Repository, error) {
	db, err := openWriter(dbPath)
	if err != nil {
		return nil, err
	}
	r, err := migrate(db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	rd, err := openReader(dbPath)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	r.rd = rd
	r.stop = make(chan struct{})
	r.done = make(chan struct{})
	go r.checkpointLoop()
	return r, nil
}

// migrate creates the tables, adds missing columns and normalises old rows.
func migrate(db *sql.DB) (*Repository, error) {

	// Create sessions table if not exists
	query := `
	CREATE TABLE IF NOT EXISTS sessions (
		id TEXT PRIMARY KEY,
		issue_key TEXT,
		branch TEXT,
		repo_name TEXT,
		remote_host TEXT,
		worktree_path TEXT,
		working_directory TEXT,
		tmux_session TEXT,
		backend TEXT,
		mutagen_sync_id TEXT,
		local_path TEXT,
		agent_name TEXT,
		agent_model TEXT,
		status TEXT,
		tunnels_json TEXT,
		created_at DATETIME,
		updated_at DATETIME
	);`

	if _, err := db.Exec(query); err != nil {
		return nil, fmt.Errorf("failed to create sessions table: %w", err)
	}

	// Add missing columns if they don't exist (for existing databases)
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN mutagen_sync_id TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN local_path TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN working_directory TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN tunnels_json TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN aws_profile TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN aws_config_json TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN agent_model TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN launch_model TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN launch_effort TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN tier TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN mode TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN backend TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN trigger_source TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN trigger_event_id TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN autonomous_config_json TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN name TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN group_name TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN agent_session_id TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN agent_session_path TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN agent_title TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN agent_ended TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN hook_state TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN hook_state_message TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN hook_state_source TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN hook_state_seq INTEGER")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN hook_state_at DATETIME")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN parent_id TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN watch_pr TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN review_pr TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN fix_pr TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN role TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN issue_type TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN base_branch TEXT")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN budget_tokens INTEGER NOT NULL DEFAULT 0")
	_, _ = db.Exec("ALTER TABLE sessions ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0")

	// Columns added by ALTER TABLE leave NULL on every pre-existing row, and
	// Save's `COALESCE(NULLIF(excluded.mode, ''), sessions.mode)` keeps that NULL
	// in place for any session saved without an explicit mode. Normalise them to
	// the empty string so callers see a value rather than NULL. The scans tolerate
	// NULL as well; this keeps the stored data honest.
	if _, err := db.Exec("UPDATE sessions SET mode = '' WHERE mode IS NULL"); err != nil {
		return nil, fmt.Errorf("failed to normalise session mode: %w", err)
	}
	if _, err := db.Exec("UPDATE sessions SET status = '' WHERE status IS NULL"); err != nil {
		return nil, fmt.Errorf("failed to normalise session status: %w", err)
	}
	if _, err := db.Exec("UPDATE sessions SET name = '' WHERE name IS NULL"); err != nil {
		return nil, fmt.Errorf("failed to normalise session name: %w", err)
	}
	if _, err := db.Exec("UPDATE sessions SET group_name = '' WHERE group_name IS NULL"); err != nil {
		return nil, fmt.Errorf("failed to normalise session group: %w", err)
	}
	// A NULL backend is a row written before the column existed, when every
	// session ran in tmux. Mark it legacy so it is never revived as pty. An
	// empty backend means no terminal is recorded and stays as it is.
	if _, err := db.Exec("UPDATE sessions SET backend = ? WHERE backend IS NULL", domain.BackendLegacyTmux); err != nil {
		return nil, fmt.Errorf("failed to mark sessions with no backend as legacy: %w", err)
	}

	// Sessions created before v0.8.11 stored per-session "aiman-<id>" AWS profiles that
	// are no longer written to ~/.aws. Drop them on open so those sessions stop
	// exporting an AWS_PROFILE that cannot resolve. `aiman clear-aws-profiles` reports
	// what this removed.
	clearedAWSProfiles, err := clearLegacyAWSProfilesOnOpen(db)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`DELETE FROM sessions WHERE id LIKE 'pending-%'`); err != nil {
		return nil, fmt.Errorf("failed to drop ephemeral create placeholders: %w", err)
	}

	// #nosec G101 -- DDL for the secrets table; the detector matches the variable name,
	// and no credential appears here.
	secretsQuery := `
	CREATE TABLE IF NOT EXISTS secrets (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT ''
	);`
	if _, err := db.Exec(secretsQuery); err != nil {
		return nil, fmt.Errorf("failed to create secrets table: %w", err)
	}

	snapQuery := `
	CREATE TABLE IF NOT EXISTS session_snapshots (
		id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL,
		issue_key TEXT,
		branch TEXT,
		repo_name TEXT,
		agent_name TEXT,
		worktree_path TEXT,
		summary TEXT,
		next_steps_json TEXT,
		agent_state TEXT,
		pane_content BLOB,
		injected_at DATETIME,
		created_at DATETIME NOT NULL
	);`
	if _, err := db.Exec(snapQuery); err != nil {
		return nil, fmt.Errorf("failed to create session_snapshots table: %w", err)
	}
	_, _ = db.Exec("ALTER TABLE session_snapshots ADD COLUMN worktree_path TEXT")
	_, _ = db.Exec("ALTER TABLE session_snapshots ADD COLUMN overview_json TEXT")
	_, _ = db.Exec("ALTER TABLE session_snapshots ADD COLUMN details_json TEXT")
	_, _ = db.Exec("ALTER TABLE session_snapshots ADD COLUMN actions_json TEXT")

	promptQuery := `
	CREATE TABLE IF NOT EXISTS scheduled_prompts (
		id TEXT PRIMARY KEY,
		cron_expr TEXT NOT NULL,
		prompt TEXT NOT NULL,
		session_ids_json TEXT NOT NULL,
		created_at DATETIME NOT NULL,
		last_run_at DATETIME NOT NULL
	);`
	if _, err := db.Exec(promptQuery); err != nil {
		return nil, fmt.Errorf("failed to create scheduled_prompts table: %w", err)
	}

	steerQuery := `
	CREATE TABLE IF NOT EXISTS steer_notes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		session_id TEXT NOT NULL,
		author TEXT NOT NULL,
		text TEXT NOT NULL,
		created_at DATETIME NOT NULL,
		delivered_at DATETIME
	);
	CREATE INDEX IF NOT EXISTS idx_steer_notes_session_delivered ON steer_notes (session_id, delivered_at);`
	if _, err := db.Exec(steerQuery); err != nil {
		return nil, fmt.Errorf("failed to create steer_notes table: %w", err)
	}
	// "from" is the sender of a peer note; rows written before it stay NULL.
	_, _ = db.Exec(`ALTER TABLE steer_notes ADD COLUMN "from" TEXT`)
	_, _ = db.Exec(`ALTER TABLE steer_notes ADD COLUMN quiet INTEGER DEFAULT 0`)
	// kind is "feed" for a feed push note, empty for every other note.
	_, _ = db.Exec(`ALTER TABLE steer_notes ADD COLUMN kind TEXT NOT NULL DEFAULT ''`)

	if err := ensureUsageTables(db); err != nil {
		return nil, fmt.Errorf("failed to create usage tables: %w", err)
	}

	if err := ensureSessionEvents(db); err != nil {
		return nil, fmt.Errorf("failed to create session events table: %w", err)
	}

	if err := ensureNotifyTables(db); err != nil {
		return nil, fmt.Errorf("failed to create notification tables: %w", err)
	}

	if err := ensureCITables(db); err != nil {
		return nil, fmt.Errorf("failed to create CI tables: %w", err)
	}

	if err := ensureForgottenSessions(db); err != nil {
		return nil, fmt.Errorf("failed to create forgotten sessions table: %w", err)
	}

	if err := ensureSessionRepos(db); err != nil {
		return nil, fmt.Errorf("failed to create session repos table: %w", err)
	}

	if err := ensureHarnessShares(db); err != nil {
		return nil, fmt.Errorf("failed to create harness share tables: %w", err)
	}

	if err := ensureFeedTables(db); err != nil {
		return nil, fmt.Errorf("failed to create feed tables: %w", err)
	}
	if err := ensureFeedPushNotes(db); err != nil {
		return nil, fmt.Errorf("failed to create feed push notes table: %w", err)
	}
	if err := dropMemoryEngineTables(db); err != nil {
		return nil, fmt.Errorf("failed to drop memory engine tables: %w", err)
	}

	return &Repository{
		db:            db,
		clearedOnOpen: clearedAWSProfiles,
	}, nil
}

func (r *Repository) Save(ctx context.Context, s *domain.Session) error {
	if domain.IsEphemeralSessionID(s.ID) {
		return nil
	}
	var tunnelsJSON any
	if s.Tunnels != nil {
		encoded, err := json.Marshal(s.Tunnels)
		if err != nil {
			return fmt.Errorf("failed to encode session tunnels: %w", err)
		}
		tunnelsJSON = string(encoded)
	}

	var awsConfigJSON string
	if s.AWSConfig != nil {
		if b, err := json.Marshal(s.AWSConfig); err == nil {
			awsConfigJSON = string(b)
		}
	}

	var autonomousConfigJSON string
	if s.AutonomousConfig != nil {
		if b, err := json.Marshal(s.AutonomousConfig); err == nil {
			autonomousConfigJSON = string(b)
		}
	}

	query := `
	INSERT INTO sessions (id, name, group_name, parent_id, issue_key, branch, base_branch, repo_name, remote_host, worktree_path, working_directory, tmux_session, backend, mutagen_sync_id, local_path, agent_name, agent_model, launch_model, launch_effort, tier, status, mode, trigger_source, trigger_event_id, autonomous_config_json, tunnels_json, aws_config_json, agent_session_id, agent_session_path, agent_title, agent_ended, hook_state, hook_state_message, hook_state_source, hook_state_seq, hook_state_at, budget_tokens, watch_pr, review_pr, fix_pr, role, issue_type, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(id) DO UPDATE SET
		name = COALESCE(NULLIF(excluded.name, ''), sessions.name),
		group_name = COALESCE(NULLIF(excluded.group_name, ''), sessions.group_name),
		parent_id = COALESCE(NULLIF(excluded.parent_id, ''), sessions.parent_id),
		issue_key = COALESCE(NULLIF(excluded.issue_key, ''), sessions.issue_key),
		branch = COALESCE(NULLIF(excluded.branch, ''), sessions.branch),
		base_branch = COALESCE(NULLIF(excluded.base_branch, ''), sessions.base_branch),
		repo_name = COALESCE(NULLIF(excluded.repo_name, ''), sessions.repo_name),
		remote_host = COALESCE(NULLIF(excluded.remote_host, ''), sessions.remote_host),
		worktree_path = COALESCE(NULLIF(excluded.worktree_path, ''), sessions.worktree_path),
		working_directory = COALESCE(NULLIF(excluded.working_directory, ''), sessions.working_directory),
		tmux_session = COALESCE(NULLIF(excluded.tmux_session, ''), sessions.tmux_session),
		backend = COALESCE(NULLIF(excluded.backend, ''), sessions.backend),
		mutagen_sync_id = COALESCE(NULLIF(excluded.mutagen_sync_id, ''), sessions.mutagen_sync_id),
		local_path = COALESCE(NULLIF(excluded.local_path, ''), sessions.local_path),
		agent_name = COALESCE(NULLIF(excluded.agent_name, ''), sessions.agent_name),
		agent_model = COALESCE(NULLIF(excluded.agent_model, ''), sessions.agent_model),
		launch_model = COALESCE(NULLIF(excluded.launch_model, ''), sessions.launch_model),
		launch_effort = COALESCE(NULLIF(excluded.launch_effort, ''), sessions.launch_effort),
		tier = COALESCE(NULLIF(excluded.tier, ''), sessions.tier),
		status = excluded.status,
		mode = COALESCE(NULLIF(excluded.mode, ''), sessions.mode),
		trigger_source = COALESCE(NULLIF(excluded.trigger_source, ''), sessions.trigger_source),
		trigger_event_id = COALESCE(NULLIF(excluded.trigger_event_id, ''), sessions.trigger_event_id),
		autonomous_config_json = COALESCE(excluded.autonomous_config_json, sessions.autonomous_config_json),
		tunnels_json = COALESCE(excluded.tunnels_json, sessions.tunnels_json),
		aws_config_json = COALESCE(excluded.aws_config_json, sessions.aws_config_json),
		agent_session_id = COALESCE(NULLIF(excluded.agent_session_id, ''), sessions.agent_session_id),
		agent_session_path = COALESCE(NULLIF(excluded.agent_session_path, ''), sessions.agent_session_path),
		agent_title = COALESCE(NULLIF(excluded.agent_title, ''), sessions.agent_title),
		agent_ended = COALESCE(NULLIF(excluded.agent_ended, ''), sessions.agent_ended),
		hook_state = COALESCE(NULLIF(excluded.hook_state, ''), sessions.hook_state),
		hook_state_message = COALESCE(NULLIF(excluded.hook_state_message, ''), sessions.hook_state_message),
		hook_state_source = COALESCE(NULLIF(excluded.hook_state_source, ''), sessions.hook_state_source),
		hook_state_seq = CASE WHEN excluded.hook_state_seq = 0 THEN sessions.hook_state_seq ELSE excluded.hook_state_seq END,
		hook_state_at = COALESCE(excluded.hook_state_at, sessions.hook_state_at),
		budget_tokens = CASE WHEN excluded.budget_tokens != 0 THEN excluded.budget_tokens ELSE sessions.budget_tokens END,
		watch_pr = COALESCE(NULLIF(excluded.watch_pr, ''), sessions.watch_pr),
		review_pr = COALESCE(NULLIF(excluded.review_pr, ''), sessions.review_pr),
		fix_pr = COALESCE(NULLIF(excluded.fix_pr, ''), sessions.fix_pr),
		role = COALESCE(NULLIF(excluded.role, ''), sessions.role),
		issue_type = COALESCE(NULLIF(excluded.issue_type, ''), sessions.issue_type),
		updated_at = excluded.updated_at;
	`

	updatedAt := s.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now()
	}
	ended := ""
	if s.AgentEnded {
		ended = "1"
	}
	var hookAt any
	if !s.HookStateAt.IsZero() {
		hookAt = s.HookStateAt
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to save session: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	before, found, err := readIdentity(ctx, tx, s.ID)
	if err != nil {
		return fmt.Errorf("failed to save session: %w", err)
	}
	_, err = tx.ExecContext(ctx, query,
		s.ID, s.Name, s.Group, s.ParentID, s.IssueKey, s.Branch, s.BaseBranch, s.RepoName, s.RemoteHost, s.WorktreePath, s.WorkingDirectory, s.TerminalName, s.Backend, s.MutagenSyncID, s.LocalPath, s.AgentName, s.AgentModel, s.LaunchModel, s.LaunchEffort, s.Tier, string(s.Status), string(s.Mode), s.TriggerSource, s.TriggerEventID, autonomousConfigJSON, tunnelsJSON, awsConfigJSON, s.AgentSessionID, s.AgentSessionPath, s.AgentTitle, ended, string(s.HookState), s.HookStateMessage, s.HookStateSource, s.HookStateSeq, hookAt, s.BudgetTokens, s.WatchPR, s.ReviewPR, s.FixPR, string(s.Role), s.IssueType, s.CreatedAt, updatedAt)
	if err != nil {
		return fmt.Errorf("failed to save session: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to save session: %w", err)
	}
	kind := ChangeOther
	if !found || before.changedBy(s) {
		kind = ChangeIdentity
	}
	r.changed(kind)
	return nil
}

// ClearNativeAgentIdentity drops vendor conversation identity, hook latch
// fields and the launch model, effort and tier. Save cannot clear them: COALESCE
// keeps the previous non-empty values when discovery writes blanks. An agent
// switch needs a real wipe so the next start does not --resume the previous
// agent's conversation or pass it the previous agent's model.
func (r *Repository) ClearNativeAgentIdentity(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	err := r.changedIf(ChangeIdentity, execErr(r.db.ExecContext(ctx, `
		UPDATE sessions SET
			agent_session_id = '',
			agent_session_path = '',
			agent_title = '',
			agent_ended = '',
			launch_model = '',
			launch_effort = '',
			tier = '',
			hook_state = '',
			hook_state_message = '',
			hook_state_source = '',
			hook_state_seq = 0,
			hook_state_at = NULL,
			updated_at = ?
		WHERE id = ?;`, time.Now(), id)))
	if err != nil {
		return fmt.Errorf("clearing native agent identity: %w", err)
	}
	return nil
}

// ClearLaunchModel drops the session's launch model and effort, which Save
// cannot clear. serve calls it when a registered session names a different
// agent than its row.
func (r *Repository) ClearLaunchModel(ctx context.Context, id string) error {
	err := r.changedIf(ChangeOther, execErr(r.db.ExecContext(ctx, `UPDATE sessions SET launch_model = '', launch_effort = '', tier = '', updated_at = ? WHERE id = ?;`,
		time.Now(), strings.TrimSpace(id))))
	if err != nil {
		return fmt.Errorf("clearing launch model: %w", err)
	}
	return nil
}

// ClearAgentEnded retracts the SessionEnd latch. Save cannot: its COALESCE
// keeps the stored value when the incoming one is empty, and an unset
// AgentEnded is stored as empty.
func (r *Repository) ClearAgentEnded(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if err := r.changedIf(ChangeOther, execErr(r.db.ExecContext(ctx, `UPDATE sessions SET agent_ended = '' WHERE id = ?;`, id))); err != nil {
		return fmt.Errorf("clearing agent ended: %w", err)
	}
	return nil
}

// SetPinned writes the session's pin. Save never writes the column, so a
// discovery save, which cannot know the pin, neither sets nor clears it.
func (r *Repository) SetPinned(ctx context.Context, id string, pinned bool) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	v := 0
	if pinned {
		v = 1
	}
	if err := r.changedIf(ChangeIdentity, execErr(r.db.ExecContext(ctx, `UPDATE sessions SET pinned = ? WHERE id = ?;`, v, id))); err != nil {
		return fmt.Errorf("setting pin: %w", err)
	}
	return nil
}

func (r *Repository) Get(ctx context.Context, id string) (*domain.Session, error) {
	query := "SELECT " + sessionSelectCols + " FROM sessions WHERE id = ?;"
	s, err := scanSession(r.rd.QueryRowContext(ctx, query, id))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("session not found: %w", err)
		}
		return nil, fmt.Errorf("failed to get session: %w", err)
	}
	ms, err := r.loadMembers(ctx, id)
	if err != nil {
		return nil, err
	}
	s.Members = ms[id]
	return &s, nil
}

func (r *Repository) List(ctx context.Context) ([]domain.Session, error) {
	query := "SELECT " + sessionSelectCols + " FROM sessions ORDER BY updated_at DESC;"

	rows, err := r.rd.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list sessions: %w", err)
	}
	defer rows.Close()

	var sessions []domain.Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan session: %w", err)
		}
		sessions = append(sessions, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to list sessions: %w", err)
	}
	ms, err := r.loadMembers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range sessions {
		sessions[i].Members = ms[sessions[i].ID]
	}
	return sessions, nil
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	if err := r.changedIf(ChangeIdentity, r.deleteSessionRows(ctx, id)); err != nil {
		return fmt.Errorf("failed to delete session: %w", err)
	}
	return nil
}

// SaveSnapshot creates or replaces a session snapshot.
func (r *Repository) SaveSnapshot(ctx context.Context, s *domain.SessionSnapshot) error {
	stepsJSON, err := json.Marshal(s.NextSteps)
	if err != nil {
		return fmt.Errorf("failed to marshal next_steps: %w", err)
	}
	overviewJSON, _ := json.Marshal(s.Overview)
	detailsJSON, _ := json.Marshal(s.Details)
	actionsJSON, _ := json.Marshal(s.Actions)

	var injectedAt *time.Time
	if s.InjectedAt != nil {
		injectedAt = s.InjectedAt
	}
	query := `
	INSERT OR REPLACE INTO session_snapshots
		(id, session_id, issue_key, branch, repo_name, agent_name, worktree_path,
		 summary, overview_json, details_json, actions_json, next_steps_json,
		 agent_state, pane_content, injected_at, created_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
	_, err = r.exec(ctx, query,
		s.ID, s.SessionID, s.IssueKey, s.Branch, s.RepoName, s.AgentName, s.WorktreePath,
		s.Summary, string(overviewJSON), string(detailsJSON), string(actionsJSON), string(stepsJSON),
		string(s.AgentState), s.PaneContent, injectedAt, s.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save snapshot: %w", err)
	}
	return nil
}

const snapshotSelectCols = `id, session_id, issue_key, branch, repo_name, agent_name, worktree_path,
	summary, overview_json, details_json, actions_json, next_steps_json,
	agent_state, pane_content, injected_at, created_at`

// GetLatestSnapshot returns the most recent snapshot for a session, or nil.
func (r *Repository) GetLatestSnapshot(ctx context.Context, sessionID string) (*domain.SessionSnapshot, error) {
	query := `SELECT ` + snapshotSelectCols + ` FROM session_snapshots WHERE session_id = ? ORDER BY created_at DESC LIMIT 1;`
	row := r.rd.QueryRowContext(ctx, query, sessionID)
	s, err := scanSnapshot(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get latest snapshot: %w", err)
	}
	return s, nil
}

// ListSnapshots returns all snapshots for a session, newest first.
func (r *Repository) ListSnapshots(ctx context.Context, sessionID string) ([]domain.SessionSnapshot, error) {
	query := `SELECT ` + snapshotSelectCols + ` FROM session_snapshots WHERE session_id = ? ORDER BY created_at DESC;`
	rows, err := r.rd.QueryContext(ctx, query, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to list snapshots: %w", err)
	}
	defer rows.Close()
	return scanSnapshots(rows)
}

// ListAllSnapshots returns all snapshots across sessions, newest first.
func (r *Repository) ListAllSnapshots(ctx context.Context) ([]domain.SessionSnapshot, error) {
	query := `SELECT ` + snapshotSelectCols + ` FROM session_snapshots ORDER BY created_at DESC;`
	rows, err := r.rd.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list all snapshots: %w", err)
	}
	defer rows.Close()
	return scanSnapshots(rows)
}

// MarkSnapshotInjected records the time a snapshot was injected for resume.
func (r *Repository) MarkSnapshotInjected(ctx context.Context, id string) error {
	_, err := r.exec(ctx, "UPDATE session_snapshots SET injected_at = ? WHERE id = ?;", time.Now(), id)
	if err != nil {
		return fmt.Errorf("failed to mark snapshot injected: %w", err)
	}
	return nil
}

// DeleteSnapshot removes a snapshot by ID.
func (r *Repository) DeleteSnapshot(ctx context.Context, id string) error {
	_, err := r.exec(ctx, "DELETE FROM session_snapshots WHERE id = ?;", id)
	if err != nil {
		return fmt.Errorf("failed to delete snapshot: %w", err)
	}
	return nil
}

type snapshotScanner interface {
	Scan(dest ...any) error
}

func scanSnapshot(row snapshotScanner) (*domain.SessionSnapshot, error) {
	var s domain.SessionSnapshot
	var stepsJSON, overviewJSON, detailsJSON, actionsJSON string
	var injectedAt sql.NullTime
	var createdAt sql.NullTime
	err := row.Scan(
		&s.ID, &s.SessionID, &s.IssueKey, &s.Branch, &s.RepoName, &s.AgentName, &s.WorktreePath,
		&s.Summary, &overviewJSON, &detailsJSON, &actionsJSON, &stepsJSON,
		&s.AgentState, &s.PaneContent, &injectedAt, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	if injectedAt.Valid {
		t := injectedAt.Time
		s.InjectedAt = &t
	}
	if createdAt.Valid {
		s.CreatedAt = createdAt.Time
	}
	unmarshalJSON := func(raw string, dest *[]string) {
		if raw != "" && raw != "null" {
			_ = json.Unmarshal([]byte(raw), dest)
		}
	}
	unmarshalJSON(overviewJSON, &s.Overview)
	unmarshalJSON(detailsJSON, &s.Details)
	unmarshalJSON(actionsJSON, &s.Actions)
	unmarshalJSON(stepsJSON, &s.NextSteps)
	return &s, nil
}

func scanSnapshots(rows *sql.Rows) ([]domain.SessionSnapshot, error) {
	var result []domain.SessionSnapshot
	for rows.Next() {
		s, err := scanSnapshot(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan snapshot: %w", err)
		}
		result = append(result, *s)
	}
	return result, rows.Err()
}

// ListSecrets returns all globally stored secrets.
func (r *Repository) ListSecrets(ctx context.Context) ([]domain.Secret, error) {
	rows, err := r.rd.QueryContext(ctx, "SELECT key, value, description FROM secrets ORDER BY key;")
	if err != nil {
		return nil, fmt.Errorf("failed to list secrets: %w", err)
	}
	defer rows.Close()
	var secrets []domain.Secret
	for rows.Next() {
		var s domain.Secret
		if err := rows.Scan(&s.Key, &s.Value, &s.Description); err != nil {
			return nil, fmt.Errorf("failed to scan secret: %w", err)
		}
		secrets = append(secrets, s)
	}
	return secrets, rows.Err()
}

// SaveSecret upserts a secret by key.
func (r *Repository) SaveSecret(ctx context.Context, s domain.Secret) error {
	_, err := r.exec(ctx,
		"INSERT INTO secrets (key, value, description) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, description = excluded.description;",
		s.Key, s.Value, s.Description)
	if err != nil {
		return fmt.Errorf("failed to save secret: %w", err)
	}
	return nil
}

// DeleteSecret removes a secret by key.
func (r *Repository) DeleteSecret(ctx context.Context, key string) error {
	_, err := r.exec(ctx, "DELETE FROM secrets WHERE key = ?;", key)
	if err != nil {
		return fmt.Errorf("failed to delete secret: %w", err)
	}
	return nil
}

// Scheduled Prompts persistence
func (r *Repository) SaveScheduledPrompt(ctx context.Context, sp *domain.ScheduledPrompt) error {
	idsJSON, err := json.Marshal(sp.SessionIDs)
	if err != nil {
		return fmt.Errorf("failed to encode session ids: %w", err)
	}
	query := `
	INSERT INTO scheduled_prompts (id, cron_expr, prompt, session_ids_json, created_at, last_run_at)
	VALUES (?, ?, ?, ?, ?, ?)
	ON CONFLICT(id) DO UPDATE SET
		cron_expr = excluded.cron_expr,
		prompt = excluded.prompt,
		session_ids_json = excluded.session_ids_json,
		last_run_at = excluded.last_run_at;`

	if sp.CreatedAt.IsZero() {
		sp.CreatedAt = time.Now()
	}
	_, err = r.exec(ctx, query, sp.ID, sp.CronExpr, sp.Prompt, string(idsJSON), sp.CreatedAt, sp.LastRunAt)
	if err != nil {
		return fmt.Errorf("failed to save scheduled prompt: %w", err)
	}
	return nil
}

func (r *Repository) GetScheduledPrompt(ctx context.Context, id string) (*domain.ScheduledPrompt, error) {
	query := `SELECT id, cron_expr, prompt, session_ids_json, created_at, last_run_at FROM scheduled_prompts WHERE id = ?;`
	row := r.rd.QueryRowContext(ctx, query, id)
	return scanScheduledPrompt(row)
}

func (r *Repository) ListScheduledPrompts(ctx context.Context) ([]domain.ScheduledPrompt, error) {
	query := `SELECT id, cron_expr, prompt, session_ids_json, created_at, last_run_at FROM scheduled_prompts ORDER BY created_at DESC;`
	rows, err := r.rd.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list scheduled prompts: %w", err)
	}
	defer rows.Close()
	var result []domain.ScheduledPrompt
	for rows.Next() {
		sp, err := scanScheduledPrompt(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan scheduled prompt: %w", err)
		}
		result = append(result, *sp)
	}
	return result, rows.Err()
}

func (r *Repository) DeleteScheduledPrompt(ctx context.Context, id string) error {
	_, err := r.exec(ctx, "DELETE FROM scheduled_prompts WHERE id = ?;", id)
	if err != nil {
		return fmt.Errorf("failed to delete scheduled prompt: %w", err)
	}
	return nil
}

type spScanner interface {
	Scan(dest ...any) error
}

func scanScheduledPrompt(row spScanner) (*domain.ScheduledPrompt, error) {
	var sp domain.ScheduledPrompt
	var idsJSON string
	var createdAt, lastRunAt sql.NullTime
	err := row.Scan(&sp.ID, &sp.CronExpr, &sp.Prompt, &idsJSON, &createdAt, &lastRunAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("scheduled prompt not found: %w", err)
		}
		return nil, err
	}
	if idsJSON != "" && idsJSON != "null" {
		_ = json.Unmarshal([]byte(idsJSON), &sp.SessionIDs)
	}
	if createdAt.Valid {
		sp.CreatedAt = createdAt.Time
	}
	if lastRunAt.Valid {
		sp.LastRunAt = lastRunAt.Time
	}
	return &sp, nil
}

// deleteSessionRows removes a session and its workspace members together.
func (r *Repository) deleteSessionRows(ctx context.Context, id string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM session_repos WHERE session_id = ?;`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?;`, id); err != nil {
		return err
	}
	return tx.Commit()
}
