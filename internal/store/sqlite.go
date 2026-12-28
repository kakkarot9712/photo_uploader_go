// Package store provides persistent SQLite storage for sessions, upload batches,
// and gallery synchronization state using a pure-Go driver (no CGO).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // Register pure-Go SQLite driver.
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("record not found")

// Batch status values.
const (
	BatchStatusPending   = "pending"
	BatchStatusPartial   = "partial"
	BatchStatusCompleted = "completed"
	BatchStatusFailed    = "failed"
	BatchStatusDeleted   = "deleted"
)

// Upload item status values.
const (
	ItemStatusPending   = "pending"
	ItemStatusCompleted = "completed"
	ItemStatusFailed    = "failed"
	ItemStatusExpired   = "expired"
	ItemStatusDeleted   = "deleted"
)

// Session represents an authenticated administrator session.
type Session struct {
	TokenHash string
	Username  string
	CSRFToken string
	ExpiresAt time.Time
	CreatedAt time.Time
}

// UploadBatch represents a group of presigned uploads requested together.
type UploadBatch struct {
	ID          string
	Status      string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	CompletedAt *time.Time
	Items       []UploadItem
}

// UploadItem represents a single file within an upload batch.
type UploadItem struct {
	ID               string
	BatchID          string
	ObjectKey        string
	OriginalFilename string
	ContentType      string
	DeclaredSize     int64
	ActualSize       *int64
	ETag             string
	Status           string
	ErrorMsg         string
	ExpiresAt        time.Time
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// GallerySyncState persists pending and historical gallery synchronization metadata.
type GallerySyncState struct {
	Pending             bool
	PendingReason       string
	AffectedPaths       []string
	LastScanRequestedAt *time.Time
	LastScanCompletedAt *time.Time
	LastError           string
	ConsecutiveFailures int
	NextAttemptAt       *time.Time
	UpdatedAt           time.Time
}

// Store wraps the SQLite database connection.
type Store struct {
	db *sql.DB
}

// Open opens (and initializes schema in) a SQLite database at dbPath.
// Pass ":memory:" for an isolated in-memory database (used in tests).
func Open(ctx context.Context, dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("create data directory: %w", err)
		}
	}

	dsn := dbPath
	if dbPath != ":memory:" {
		dsn = dbPath + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection prevents SQLITE_BUSY contention and minimizes memory on Raspberry Pi.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	if dbPath == ":memory:" {
		if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("enable foreign keys: %w", err)
		}
	}

	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite schema: %w", err)
	}
	return s, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	username   TEXT NOT NULL,
	csrf_token TEXT NOT NULL,
	expires_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS upload_batches (
	id           TEXT PRIMARY KEY,
	status       TEXT NOT NULL,
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL,
	completed_at INTEGER
);

CREATE TABLE IF NOT EXISTS upload_items (
	id                TEXT PRIMARY KEY,
	batch_id          TEXT NOT NULL REFERENCES upload_batches(id) ON DELETE CASCADE,
	object_key        TEXT NOT NULL UNIQUE,
	original_filename TEXT NOT NULL,
	content_type      TEXT NOT NULL,
	declared_size     INTEGER NOT NULL,
	actual_size       INTEGER,
	etag              TEXT NOT NULL DEFAULT '',
	status            TEXT NOT NULL,
	error_msg         TEXT NOT NULL DEFAULT '',
	expires_at        INTEGER NOT NULL,
	created_at        INTEGER NOT NULL,
	updated_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_upload_items_batch_id ON upload_items(batch_id);
CREATE INDEX IF NOT EXISTS idx_upload_items_status_expires ON upload_items(status, expires_at);

CREATE TABLE IF NOT EXISTS gallery_sync_state (
	id                     INTEGER PRIMARY KEY CHECK (id = 1),
	pending                INTEGER NOT NULL DEFAULT 0,
	pending_reason         TEXT NOT NULL DEFAULT '',
	affected_paths_json    TEXT NOT NULL DEFAULT '[]',
	last_scan_requested_at INTEGER,
	last_scan_completed_at INTEGER,
	last_error             TEXT NOT NULL DEFAULT '',
	consecutive_failures   INTEGER NOT NULL DEFAULT 0,
	next_attempt_at        INTEGER,
	updated_at             INTEGER NOT NULL
);

INSERT OR IGNORE INTO gallery_sync_state (id, pending, updated_at) VALUES (1, 0, strftime('%s', 'now'));
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return err
	}
	return nil
}

// CreateSession stores a new session record.
func (s *Store) CreateSession(ctx context.Context, sess Session) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO sessions (token_hash, username, csrf_token, expires_at, created_at)
VALUES (?, ?, ?, ?, ?)`,
		sess.TokenHash, sess.Username, sess.CSRFToken,
		sess.ExpiresAt.UTC().Unix(), sess.CreatedAt.UTC().Unix(),
	)
	return err
}

// GetSession retrieves a session by its hashed token.
func (s *Store) GetSession(ctx context.Context, tokenHash string) (*Session, error) {
	var (
		sess      Session
		expiresAt int64
		createdAt int64
	)
	err := s.db.QueryRowContext(ctx, `
SELECT token_hash, username, csrf_token, expires_at, created_at
FROM sessions WHERE token_hash = ?`, tokenHash,
	).Scan(&sess.TokenHash, &sess.Username, &sess.CSRFToken, &expiresAt, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sess.ExpiresAt = time.Unix(expiresAt, 0).UTC()
	sess.CreatedAt = time.Unix(createdAt, 0).UTC()
	return &sess, nil
}

// DeleteSession removes a session by its hashed token.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// CleanupExpiredSessions deletes sessions expired before now.
func (s *Store) CleanupExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now.UTC().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CreateUploadBatch inserts a batch and all of its items atomically.
func (s *Store) CreateUploadBatch(ctx context.Context, batch UploadBatch) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
INSERT INTO upload_batches (id, status, created_at, updated_at, completed_at)
VALUES (?, ?, ?, ?, NULL)`,
		batch.ID, batch.Status, batch.CreatedAt.UTC().Unix(), batch.UpdatedAt.UTC().Unix(),
	)
	if err != nil {
		return err
	}

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO upload_items (
	id, batch_id, object_key, original_filename, content_type,
	declared_size, actual_size, etag, status, error_msg,
	expires_at, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, NULL, '', ?, '', ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, item := range batch.Items {
		if _, err := stmt.ExecContext(ctx,
			item.ID, batch.ID, item.ObjectKey, item.OriginalFilename, item.ContentType,
			item.DeclaredSize, item.Status,
			item.ExpiresAt.UTC().Unix(), item.CreatedAt.UTC().Unix(), item.UpdatedAt.UTC().Unix(),
		); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// GetUploadBatch fetches a batch and its items by batch ID.
func (s *Store) GetUploadBatch(ctx context.Context, batchID string) (*UploadBatch, error) {
	var (
		batch       UploadBatch
		createdAt   int64
		updatedAt   int64
		completedAt sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `
SELECT id, status, created_at, updated_at, completed_at
FROM upload_batches WHERE id = ?`, batchID,
	).Scan(&batch.ID, &batch.Status, &createdAt, &updatedAt, &completedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	batch.CreatedAt = time.Unix(createdAt, 0).UTC()
	batch.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	if completedAt.Valid {
		t := time.Unix(completedAt.Int64, 0).UTC()
		batch.CompletedAt = &t
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT id, batch_id, object_key, original_filename, content_type,
       declared_size, actual_size, etag, status, error_msg,
       expires_at, created_at, updated_at
FROM upload_items
WHERE batch_id = ?
ORDER BY created_at ASC, id ASC`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			item      UploadItem
			actualSz  sql.NullInt64
			exp, c, u int64
		)
		if err := rows.Scan(
			&item.ID, &item.BatchID, &item.ObjectKey, &item.OriginalFilename, &item.ContentType,
			&item.DeclaredSize, &actualSz, &item.ETag, &item.Status, &item.ErrorMsg,
			&exp, &c, &u,
		); err != nil {
			return nil, err
		}
		if actualSz.Valid {
			v := actualSz.Int64
			item.ActualSize = &v
		}
		item.ExpiresAt = time.Unix(exp, 0).UTC()
		item.CreatedAt = time.Unix(c, 0).UTC()
		item.UpdatedAt = time.Unix(u, 0).UTC()
		batch.Items = append(batch.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &batch, nil
}

// UpdateUploadItem updates the verification result and status of a single item.
func (s *Store) UpdateUploadItem(ctx context.Context, item UploadItem) error {
	var actualSz any
	if item.ActualSize != nil {
		actualSz = *item.ActualSize
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE upload_items
SET actual_size = ?, etag = ?, status = ?, error_msg = ?, updated_at = ?
WHERE id = ?`,
		actualSz, item.ETag, item.Status, item.ErrorMsg, item.UpdatedAt.UTC().Unix(), item.ID,
	)
	return err
}

// UpdateUploadBatchStatus updates a batch's status and optional completed timestamp.
func (s *Store) UpdateUploadBatchStatus(ctx context.Context, batchID, status string, updatedAt time.Time, completedAt *time.Time) error {
	var comp any
	if completedAt != nil {
		comp = completedAt.UTC().Unix()
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE upload_batches
SET status = ?, updated_at = ?, completed_at = ?
WHERE id = ?`,
		status, updatedAt.UTC().Unix(), comp, batchID,
	)
	return err
}

// ReservedBytes returns the sum of declared sizes for active (non-expired) pending upload items.
func (s *Store) ReservedBytes(ctx context.Context, now time.Time) (int64, error) {
	var total int64
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(SUM(declared_size), 0)
FROM upload_items
WHERE status = ? AND expires_at > ?`,
		ItemStatusPending, now.UTC().Unix(),
	).Scan(&total)
	return total, err
}

// CountPendingItems returns the count of active (non-expired) pending upload items.
func (s *Store) CountPendingItems(ctx context.Context, now time.Time) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*)
FROM upload_items
WHERE status = ? AND expires_at > ?`,
		ItemStatusPending, now.UTC().Unix(),
	).Scan(&count)
	return count, err
}

// UpdateUploadItemRefresh resets a pending or expired item with a new expiry timestamp and clears its error.
func (s *Store) UpdateUploadItemRefresh(ctx context.Context, itemID string, expiresAt, updatedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE upload_items
SET status = ?, error_msg = '', expires_at = ?, updated_at = ?
WHERE id = ?`,
		ItemStatusPending, expiresAt.UTC().Unix(), updatedAt.UTC().Unix(), itemID,
	)
	return err
}

// ListExpiredPendingItems returns pending items whose presigned URL has expired.
func (s *Store) ListExpiredPendingItems(ctx context.Context, now time.Time, limit int) ([]UploadItem, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, batch_id, object_key, original_filename, content_type,
       declared_size, actual_size, etag, status, error_msg,
       expires_at, created_at, updated_at
FROM upload_items
WHERE status = ? AND expires_at <= ?
ORDER BY expires_at ASC
LIMIT ?`,
		ItemStatusPending, now.UTC().Unix(), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []UploadItem
	for rows.Next() {
		var (
			item      UploadItem
			actualSz  sql.NullInt64
			exp, c, u int64
		)
		if err := rows.Scan(
			&item.ID, &item.BatchID, &item.ObjectKey, &item.OriginalFilename, &item.ContentType,
			&item.DeclaredSize, &actualSz, &item.ETag, &item.Status, &item.ErrorMsg,
			&exp, &c, &u,
		); err != nil {
			return nil, err
		}
		if actualSz.Valid {
			v := actualSz.Int64
			item.ActualSize = &v
		}
		item.ExpiresAt = time.Unix(exp, 0).UTC()
		item.CreatedAt = time.Unix(c, 0).UTC()
		item.UpdatedAt = time.Unix(u, 0).UTC()
		items = append(items, item)
	}
	return items, rows.Err()
}

// GetGallerySyncState retrieves the singleton gallery synchronization state.
func (s *Store) GetGallerySyncState(ctx context.Context) (*GallerySyncState, error) {
	var (
		st            GallerySyncState
		pendingInt    int
		pathsJSON     string
		lastReq       sql.NullInt64
		lastComp      sql.NullInt64
		nextAttemptAt sql.NullInt64
		updatedAt     int64
	)
	err := s.db.QueryRowContext(ctx, `
SELECT pending, pending_reason, affected_paths_json,
       last_scan_requested_at, last_scan_completed_at,
       last_error, consecutive_failures, next_attempt_at, updated_at
FROM gallery_sync_state WHERE id = 1`).Scan(
		&pendingInt, &st.PendingReason, &pathsJSON,
		&lastReq, &lastComp,
		&st.LastError, &st.ConsecutiveFailures, &nextAttemptAt, &updatedAt,
	)
	if err != nil {
		return nil, err
	}
	st.Pending = pendingInt != 0
	if pathsJSON != "" {
		_ = json.Unmarshal([]byte(pathsJSON), &st.AffectedPaths)
	}
	if lastReq.Valid {
		t := time.Unix(lastReq.Int64, 0).UTC()
		st.LastScanRequestedAt = &t
	}
	if lastComp.Valid {
		t := time.Unix(lastComp.Int64, 0).UTC()
		st.LastScanCompletedAt = &t
	}
	if nextAttemptAt.Valid {
		t := time.Unix(nextAttemptAt.Int64, 0).UTC()
		st.NextAttemptAt = &t
	}
	st.UpdatedAt = time.Unix(updatedAt, 0).UTC()
	return &st, nil
}

// SaveGallerySyncState persists the singleton gallery synchronization state.
func (s *Store) SaveGallerySyncState(ctx context.Context, st GallerySyncState) error {
	pendingInt := 0
	if st.Pending {
		pendingInt = 1
	}
	paths := st.AffectedPaths
	if paths == nil {
		paths = []string{}
	}
	pathsJSON, err := json.Marshal(paths)
	if err != nil {
		return err
	}
	var lastReq, lastComp, nextAttempt any
	if st.LastScanRequestedAt != nil {
		lastReq = st.LastScanRequestedAt.UTC().Unix()
	}
	if st.LastScanCompletedAt != nil {
		lastComp = st.LastScanCompletedAt.UTC().Unix()
	}
	if st.NextAttemptAt != nil {
		nextAttempt = st.NextAttemptAt.UTC().Unix()
	}
	_, err = s.db.ExecContext(ctx, `
UPDATE gallery_sync_state
SET pending = ?, pending_reason = ?, affected_paths_json = ?,
    last_scan_requested_at = ?, last_scan_completed_at = ?,
    last_error = ?, consecutive_failures = ?, next_attempt_at = ?, updated_at = ?
WHERE id = 1`,
		pendingInt, st.PendingReason, string(pathsJSON),
		lastReq, lastComp,
		st.LastError, st.ConsecutiveFailures, nextAttempt, st.UpdatedAt.UTC().Unix(),
	)
	return err
}
