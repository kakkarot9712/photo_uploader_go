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
	"strings"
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

// Upload item status values (legacy/API-compatible summary status).
const (
	ItemStatusPending   = "pending"
	ItemStatusCompleted = "completed"
	ItemStatusFailed    = "failed"
	ItemStatusExpired   = "expired"
	ItemStatusDeleted   = "deleted"
)

// Upload mode values distinguish backend local-first uploads from direct-to-R2 presigned uploads.
const (
	UploadModeRemote = "remote"
	UploadModeLocal  = "local"
)

// Persistent local-first upload lifecycle states.
const (
	LifecycleReceived                  = "RECEIVED"
	LifecycleStaging                   = "STAGING"
	LifecycleStagedLocally             = "STAGED_LOCALLY"
	LifecycleUploadingToR2             = "UPLOADING_TO_R2"
	LifecycleUploadedToR2              = "UPLOADED_TO_R2"
	LifecycleR2Verified                = "R2_VERIFIED"
	LifecycleCacheRefreshed            = "CACHE_REFRESHED"
	LifecycleImmichScanQueued          = "IMMICH_SCAN_QUEUED"
	LifecycleImmichProcessing          = "IMMICH_PROCESSING"
	LifecycleImmichProcessingCompleted = "IMMICH_PROCESSING_COMPLETED"
	LifecycleLocalCleanupPending       = "LOCAL_CLEANUP_PENDING"
	LifecycleCompleted                 = "COMPLETED"
	LifecycleFailed                    = "FAILED"
)

// Thumbnail processing status values exposed to API/frontend.
const (
	ThumbnailStatusUnknown    = "unknown"
	ThumbnailStatusPending    = "pending"
	ThumbnailStatusReady      = "ready"
	ThumbnailStatusFailed     = "failed"
	ThumbnailStatusUnverified = "unverified"
)

// Local staging cleanup status values exposed to API/frontend.
const (
	CleanupStatusNone      = "none"
	CleanupStatusStaged    = "staged"
	CleanupStatusPending   = "pending"
	CleanupStatusCompleted = "completed"
	CleanupStatusRetained  = "retained"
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
	ID                 string
	BatchID            string
	ObjectKey          string
	OriginalFilename   string
	ContentType        string
	DeclaredSize       int64
	ActualSize         *int64
	ETag               string
	Status             string
	ErrorMsg           string
	ExpiresAt          time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
	UploadMode         string
	LifecycleState     string
	LocalStagingPath   string
	ChecksumSHA256     string
	ChecksumMD5        string
	ImmichAssetID      string
	RetryCount         int
	NextAttemptAt      *time.Time
	CleanupEligibleAt  *time.Time
	StagedAt           *time.Time
	R2UploadedAt       *time.Time
	R2VerifiedAt       *time.Time
	CacheRefreshedAt   *time.Time
	ScanQueuedAt       *time.Time
	ImmichDiscoveredAt *time.Time
	ImmichProcessedAt  *time.Time
	CleanedUpAt        *time.Time
	LastErrorDetail    string
	ThumbnailStatus    string
	LocalCleanupStatus string
	ModTimeUnix        *int64
}

// LifecycleSummary holds aggregate counts of locally staged/processing upload items.
type LifecycleSummary struct {
	PendingFiles        int64
	ProcessingFiles     int64
	CleanupPendingFiles int64
	RetainedFiles       int64
	FailedFiles         int64
	StagedBytes         int64
}

// PendingAlbumItem represents a verified upload waiting to be added to an Immich album.
type PendingAlbumItem struct {
	ObjectKey string
	AlbumName string
	Attempts  int
	CreatedAt time.Time
	UpdatedAt time.Time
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

CREATE TABLE IF NOT EXISTS pending_album_sync (
	object_key TEXT PRIMARY KEY,
	album_name TEXT NOT NULL,
	attempts   INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_pending_album_sync_album ON pending_album_sync(album_name);
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return err
	}

	// Idempotent schema extensions for local-first staging & lifecycle tracking.
	migrations := []struct {
		column string
		ddl    string
	}{
		{"upload_mode", "TEXT NOT NULL DEFAULT 'remote'"},
		{"lifecycle_state", "TEXT NOT NULL DEFAULT ''"},
		{"local_staging_path", "TEXT NOT NULL DEFAULT ''"},
		{"checksum_sha256", "TEXT NOT NULL DEFAULT ''"},
		{"checksum_md5", "TEXT NOT NULL DEFAULT ''"},
		{"immich_asset_id", "TEXT NOT NULL DEFAULT ''"},
		{"retry_count", "INTEGER NOT NULL DEFAULT 0"},
		{"next_attempt_at", "INTEGER"},
		{"cleanup_eligible_at", "INTEGER"},
		{"staged_at", "INTEGER"},
		{"r2_uploaded_at", "INTEGER"},
		{"r2_verified_at", "INTEGER"},
		{"cache_refreshed_at", "INTEGER"},
		{"scan_queued_at", "INTEGER"},
		{"immich_discovered_at", "INTEGER"},
		{"immich_processed_at", "INTEGER"},
		{"cleaned_up_at", "INTEGER"},
		{"last_error_detail", "TEXT NOT NULL DEFAULT ''"},
		{"thumbnail_status", "TEXT NOT NULL DEFAULT 'unknown'"},
		{"local_cleanup_status", "TEXT NOT NULL DEFAULT 'none'"},
		{"mod_time_unix", "INTEGER"},
	}
	existingCols, err := s.tableColumns(ctx, "upload_items")
	if err != nil {
		return err
	}
	for _, m := range migrations {
		if existingCols[m.column] {
			continue
		}
		stmt := fmt.Sprintf("ALTER TABLE upload_items ADD COLUMN %s %s;", m.column, m.ddl)
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("add column upload_items.%s: %w", m.column, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_upload_items_lifecycle ON upload_items(lifecycle_state, next_attempt_at);`); err != nil {
		return err
	}
	return nil
}

func (s *Store) tableColumns(ctx context.Context, table string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s);", table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := make(map[string]bool)
	for rows.Next() {
		var (
			cid     int
			name    string
			ctype   string
			notnull int
			dflt    sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

const uploadItemSelectCols = `
	id, batch_id, object_key, original_filename, content_type,
	declared_size, actual_size, etag, status, error_msg,
	expires_at, created_at, updated_at,
	upload_mode, lifecycle_state, local_staging_path, checksum_sha256, checksum_md5,
	immich_asset_id, retry_count, next_attempt_at, cleanup_eligible_at,
	staged_at, r2_uploaded_at, r2_verified_at, cache_refreshed_at, scan_queued_at,
	immich_discovered_at, immich_processed_at, cleaned_up_at,
	last_error_detail, thumbnail_status, local_cleanup_status, mod_time_unix`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanUploadItem(sc rowScanner) (UploadItem, error) {
	var (
		item         UploadItem
		actualSz     sql.NullInt64
		exp, c, u    int64
		nextAtt      sql.NullInt64
		cleanupElig  sql.NullInt64
		stagedAt     sql.NullInt64
		r2UpAt       sql.NullInt64
		r2VerAt      sql.NullInt64
		cacheRefAt   sql.NullInt64
		scanQueuedAt sql.NullInt64
		immichDiscAt sql.NullInt64
		immichProcAt sql.NullInt64
		cleanedAt    sql.NullInt64
		modTimeUnix  sql.NullInt64
	)
	if err := sc.Scan(
		&item.ID, &item.BatchID, &item.ObjectKey, &item.OriginalFilename, &item.ContentType,
		&item.DeclaredSize, &actualSz, &item.ETag, &item.Status, &item.ErrorMsg,
		&exp, &c, &u,
		&item.UploadMode, &item.LifecycleState, &item.LocalStagingPath, &item.ChecksumSHA256, &item.ChecksumMD5,
		&item.ImmichAssetID, &item.RetryCount, &nextAtt, &cleanupElig,
		&stagedAt, &r2UpAt, &r2VerAt, &cacheRefAt, &scanQueuedAt,
		&immichDiscAt, &immichProcAt, &cleanedAt,
		&item.LastErrorDetail, &item.ThumbnailStatus, &item.LocalCleanupStatus, &modTimeUnix,
	); err != nil {
		return UploadItem{}, err
	}
	if actualSz.Valid {
		v := actualSz.Int64
		item.ActualSize = &v
	}
	item.ExpiresAt = time.Unix(exp, 0).UTC()
	item.CreatedAt = time.Unix(c, 0).UTC()
	item.UpdatedAt = time.Unix(u, 0).UTC()
	item.NextAttemptAt = nullInt64ToTime(nextAtt)
	item.CleanupEligibleAt = nullInt64ToTime(cleanupElig)
	item.StagedAt = nullInt64ToTime(stagedAt)
	item.R2UploadedAt = nullInt64ToTime(r2UpAt)
	item.R2VerifiedAt = nullInt64ToTime(r2VerAt)
	item.CacheRefreshedAt = nullInt64ToTime(cacheRefAt)
	item.ScanQueuedAt = nullInt64ToTime(scanQueuedAt)
	item.ImmichDiscoveredAt = nullInt64ToTime(immichDiscAt)
	item.ImmichProcessedAt = nullInt64ToTime(immichProcAt)
	item.CleanedUpAt = nullInt64ToTime(cleanedAt)
	if modTimeUnix.Valid {
		v := modTimeUnix.Int64
		item.ModTimeUnix = &v
	}
	if item.UploadMode == "" {
		item.UploadMode = UploadModeRemote
	}
	if item.ThumbnailStatus == "" {
		item.ThumbnailStatus = ThumbnailStatusUnknown
	}
	if item.LocalCleanupStatus == "" {
		item.LocalCleanupStatus = CleanupStatusNone
	}
	return item, nil
}

func nullInt64ToTime(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := time.Unix(n.Int64, 0).UTC()
	return &t
}

func timeToAnyUnix(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Unix()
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
	expires_at, created_at, updated_at,
	upload_mode, lifecycle_state, thumbnail_status, local_cleanup_status
) VALUES (?, ?, ?, ?, ?, ?, NULL, '', ?, '', ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, item := range batch.Items {
		mode := item.UploadMode
		if mode == "" {
			mode = UploadModeRemote
		}
		thumbStatus := item.ThumbnailStatus
		if thumbStatus == "" {
			thumbStatus = ThumbnailStatusUnknown
		}
		cleanStatus := item.LocalCleanupStatus
		if cleanStatus == "" {
			cleanStatus = CleanupStatusNone
		}
		if _, err := stmt.ExecContext(ctx,
			item.ID, batch.ID, item.ObjectKey, item.OriginalFilename, item.ContentType,
			item.DeclaredSize, item.Status,
			item.ExpiresAt.UTC().Unix(), item.CreatedAt.UTC().Unix(), item.UpdatedAt.UTC().Unix(),
			mode, item.LifecycleState, thumbStatus, cleanStatus,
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
SELECT `+uploadItemSelectCols+`
FROM upload_items
WHERE batch_id = ?
ORDER BY created_at ASC, id ASC`, batchID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		item, err := scanUploadItem(rows)
		if err != nil {
			return nil, err
		}
		batch.Items = append(batch.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &batch, nil
}

// GetUploadItem retrieves a single upload item by its upload ID.
func (s *Store) GetUploadItem(ctx context.Context, itemID string) (*UploadItem, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT `+uploadItemSelectCols+`
FROM upload_items WHERE id = ?`, itemID)
	item, err := scanUploadItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// GetUploadItemByBatchAndID retrieves a single upload item ensuring it belongs to batchID.
func (s *Store) GetUploadItemByBatchAndID(ctx context.Context, batchID, itemID string) (*UploadItem, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT `+uploadItemSelectCols+`
FROM upload_items WHERE batch_id = ? AND id = ?`, batchID, itemID)
	item, err := scanUploadItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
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

// UpdateUploadItemLifecycle persists full local-first lifecycle state and metadata for an item.
func (s *Store) UpdateUploadItemLifecycle(ctx context.Context, item UploadItem) error {
	var actualSz any
	if item.ActualSize != nil {
		actualSz = *item.ActualSize
	}
	var modTime any
	if item.ModTimeUnix != nil {
		modTime = *item.ModTimeUnix
	}
	mode := item.UploadMode
	if mode == "" {
		mode = UploadModeRemote
	}
	thumb := item.ThumbnailStatus
	if thumb == "" {
		thumb = ThumbnailStatusUnknown
	}
	clean := item.LocalCleanupStatus
	if clean == "" {
		clean = CleanupStatusNone
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE upload_items
SET actual_size = ?, etag = ?, status = ?, error_msg = ?, updated_at = ?,
    upload_mode = ?, lifecycle_state = ?, local_staging_path = ?,
    checksum_sha256 = ?, checksum_md5 = ?, immich_asset_id = ?,
    retry_count = ?, next_attempt_at = ?, cleanup_eligible_at = ?,
    staged_at = ?, r2_uploaded_at = ?, r2_verified_at = ?,
    cache_refreshed_at = ?, scan_queued_at = ?,
    immich_discovered_at = ?, immich_processed_at = ?, cleaned_up_at = ?,
    last_error_detail = ?, thumbnail_status = ?, local_cleanup_status = ?,
    mod_time_unix = ?
WHERE id = ?`,
		actualSz, item.ETag, item.Status, item.ErrorMsg, item.UpdatedAt.UTC().Unix(),
		mode, item.LifecycleState, item.LocalStagingPath,
		item.ChecksumSHA256, item.ChecksumMD5, item.ImmichAssetID,
		item.RetryCount, timeToAnyUnix(item.NextAttemptAt), timeToAnyUnix(item.CleanupEligibleAt),
		timeToAnyUnix(item.StagedAt), timeToAnyUnix(item.R2UploadedAt), timeToAnyUnix(item.R2VerifiedAt),
		timeToAnyUnix(item.CacheRefreshedAt), timeToAnyUnix(item.ScanQueuedAt),
		timeToAnyUnix(item.ImmichDiscoveredAt), timeToAnyUnix(item.ImmichProcessedAt), timeToAnyUnix(item.CleanedUpAt),
		item.LastErrorDetail, thumb, clean,
		modTime, item.ID,
	)
	return err
}

// ListItemsByLifecycleStates returns items currently in any of the given lifecycle states
// whose next_attempt_at is NULL or <= readyBefore.
func (s *Store) ListItemsByLifecycleStates(ctx context.Context, states []string, readyBefore time.Time, limit int) ([]UploadItem, error) {
	if len(states) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	placeholders := make([]string, len(states))
	args := make([]any, 0, len(states)+2)
	for i, st := range states {
		placeholders[i] = "?"
		args = append(args, st)
	}
	args = append(args, readyBefore.UTC().Unix(), limit)

	query := `
SELECT ` + uploadItemSelectCols + `
FROM upload_items
WHERE lifecycle_state IN (` + strings.Join(placeholders, ",") + `)
  AND (next_attempt_at IS NULL OR next_attempt_at <= ?)
ORDER BY COALESCE(next_attempt_at, updated_at) ASC, created_at ASC
LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []UploadItem
	for rows.Next() {
		item, err := scanUploadItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// FindDuplicateUploadItems returns active or completed upload items matching either
// the exact deterministic objectKey or the same original_filename within the exact
// same folder (supports legacy UUID-prefixed uploads created before deterministic keys).
func (s *Store) FindDuplicateUploadItems(ctx context.Context, objectKey, folderPrefix, originalFilename string) ([]UploadItem, error) {
	likePattern := escapeLikePattern(folderPrefix) + "%"
	query := `
SELECT ` + uploadItemSelectCols + `
FROM upload_items
WHERE status IN (?, ?)
  AND (
    object_key = ?
    OR (original_filename = ? AND object_key LIKE ? ESCAPE '\')
  )
ORDER BY CASE WHEN status = ? THEN 0 ELSE 1 END, updated_at DESC
LIMIT 20`
	rows, err := s.db.QueryContext(ctx, query,
		ItemStatusCompleted,
		ItemStatusPending,
		objectKey,
		originalFilename,
		likePattern,
		ItemStatusCompleted,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []UploadItem
	for rows.Next() {
		item, err := scanUploadItem(rows)
		if err != nil {
			return nil, err
		}
		if item.ObjectKey != objectKey {
			// Ensure legacy match sits in the exact same directory (not a nested subfolder).
			idx := strings.LastIndexByte(item.ObjectKey, '/')
			itemDir := ""
			if idx >= 0 {
				itemDir = item.ObjectKey[:idx+1]
			}
			if itemDir != folderPrefix {
				continue
			}
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func escapeLikePattern(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

// ListLocalItemsForVerification returns all local-mode items eligible for manual
// R2 re-verification (excludes in-progress client streams in RECEIVED/STAGING and
// already deleted items).
func (s *Store) ListLocalItemsForVerification(ctx context.Context, limit int) ([]UploadItem, error) {
	if limit <= 0 {
		limit = 5000
	}
	query := `
SELECT ` + uploadItemSelectCols + `
FROM upload_items
WHERE upload_mode = ?
  AND status != ?
  AND (
    lifecycle_state IN (?, ?, ?, ?)
    OR (r2_verified_at IS NOT NULL AND local_cleanup_status IN (?, ?, ?))
  )
ORDER BY updated_at ASC, created_at ASC
LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query,
		UploadModeLocal,
		ItemStatusDeleted,
		LifecycleStagedLocally,
		LifecycleUploadingToR2,
		LifecycleUploadedToR2,
		LifecycleFailed,
		CleanupStatusStaged,
		CleanupStatusPending,
		CleanupStatusRetained,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []UploadItem
	for rows.Next() {
		item, err := scanUploadItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// ListFlushableStagedItems returns local-mode items that are verified in R2 and
// still have a local staged copy waiting for manual flush (including COMPLETED items).
func (s *Store) ListFlushableStagedItems(ctx context.Context, limit int) ([]UploadItem, error) {
	if limit <= 0 {
		limit = 1000
	}
	query := `
SELECT ` + uploadItemSelectCols + `
FROM upload_items
WHERE upload_mode = ?
  AND r2_verified_at IS NOT NULL
  AND local_cleanup_status IN (?, ?, ?)
ORDER BY updated_at ASC, created_at ASC
LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query,
		UploadModeLocal,
		CleanupStatusStaged,
		CleanupStatusPending,
		CleanupStatusRetained,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []UploadItem
	for rows.Next() {
		item, err := scanUploadItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// ListProtectedTempPaths returns local_staging_path values for all local-mode items
// that have not yet been verified in R2, ensuring manual cleanup never deletes pending uploads.
func (s *Store) ListProtectedTempPaths(ctx context.Context) (map[string]struct{}, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT local_staging_path
FROM upload_items
WHERE upload_mode = ?
  AND r2_verified_at IS NULL
  AND local_staging_path != ''`, UploadModeLocal)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	protected := make(map[string]struct{})
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		if p = strings.TrimSpace(p); p != "" {
			protected[p] = struct{}{}
		}
	}
	return protected, rows.Err()
}

// CountLifecycleSummary aggregates counts for active local-first upload lifecycle states.
func (s *Store) CountLifecycleSummary(ctx context.Context) (LifecycleSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT lifecycle_state, local_cleanup_status, COUNT(*), COALESCE(SUM(COALESCE(actual_size, declared_size)), 0)
FROM upload_items
WHERE upload_mode = ?
  AND status NOT IN (?, ?)
GROUP BY lifecycle_state, local_cleanup_status`, UploadModeLocal, ItemStatusExpired, ItemStatusDeleted)
	if err != nil {
		return LifecycleSummary{}, err
	}
	defer rows.Close()

	var sum LifecycleSummary
	for rows.Next() {
		var (
			state       string
			cleanStatus string
			count       int64
			totalBytes  int64
		)
		if err := rows.Scan(&state, &cleanStatus, &count, &totalBytes); err != nil {
			return LifecycleSummary{}, err
		}
		if cleanStatus == CleanupStatusStaged || cleanStatus == CleanupStatusPending || cleanStatus == CleanupStatusRetained {
			sum.StagedBytes += totalBytes
		}
		switch state {
		case LifecycleStagedLocally, LifecycleUploadingToR2, LifecycleUploadedToR2:
			sum.PendingFiles += count
		case LifecycleR2Verified, LifecycleCacheRefreshed, LifecycleImmichScanQueued, LifecycleImmichProcessing, LifecycleImmichProcessingCompleted:
			sum.ProcessingFiles += count
		case LifecycleLocalCleanupPending:
			sum.CleanupPendingFiles += count
		case LifecycleCompleted:
			if cleanStatus == CleanupStatusStaged || cleanStatus == CleanupStatusPending || cleanStatus == CleanupStatusRetained {
				sum.CleanupPendingFiles += count
			}
		case LifecycleFailed:
			sum.FailedFiles += count
		}
		if cleanStatus == CleanupStatusRetained {
			sum.RetainedFiles += count
		}
	}
	return sum, rows.Err()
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
SELECT `+uploadItemSelectCols+`
FROM upload_items
WHERE status = ? AND upload_mode = ? AND expires_at <= ?
ORDER BY expires_at ASC
LIMIT ?`,
		ItemStatusPending, UploadModeRemote, now.UTC().Unix(), limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []UploadItem
	for rows.Next() {
		item, err := scanUploadItem(rows)
		if err != nil {
			return nil, err
		}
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

// HasPendingPreR2LocalUploads reports whether any local-first upload item has not yet
// been uploaded and verified in R2.
//
// Files already received on disk (STAGING, STAGED_LOCALLY, UPLOADING_TO_R2, UPLOADED_TO_R2)
// always block until they reach R2_VERIFIED or terminal FAILED.
// Un-sent RECEIVED placeholders only block while unexpired AND their batch still shows
// recent client upload activity (within 60s), so a single skipped/cancelled/client-failed
// item never stalls the Immich scan for 10+ minutes.
func (s *Store) HasPendingPreR2LocalUploads(ctx context.Context, now time.Time) (bool, error) {
	nowUnix := now.UTC().Unix()
	activeCutoff := now.UTC().Add(-60 * time.Second).Unix()
	var exists int
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS(
	SELECT 1 FROM upload_items
	WHERE upload_mode = ?
	  AND (
		lifecycle_state IN (?, ?, ?, ?)
		OR (
			lifecycle_state = ?
			AND expires_at > ?
			AND EXISTS (
				SELECT 1 FROM upload_items AS b
				WHERE b.batch_id = upload_items.batch_id
				  AND b.upload_mode = ?
				  AND (
					b.lifecycle_state = ?
					OR COALESCE(b.staged_at, b.created_at) >= ?
				  )
			)
		)
	  )
)`,
		UploadModeLocal,
		LifecycleStaging, LifecycleStagedLocally, LifecycleUploadingToR2, LifecycleUploadedToR2,
		LifecycleReceived, nowUnix,
		UploadModeLocal,
		LifecycleStaging, activeCutoff,
	).Scan(&exists)
	return exists != 0, err
}

// EnqueuePendingAlbumItems persistently records verified object keys that must be added
// to an Immich album once uploads and library scanning finish.
func (s *Store) EnqueuePendingAlbumItems(ctx context.Context, items []PendingAlbumItem) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO pending_album_sync (object_key, album_name, attempts, created_at, updated_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(object_key) DO UPDATE SET
	album_name = excluded.album_name,
	attempts = 0,
	updated_at = excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, it := range items {
		if it.ObjectKey == "" || it.AlbumName == "" {
			continue
		}
		created := it.CreatedAt.UTC().Unix()
		updated := it.UpdatedAt.UTC().Unix()
		if _, err := stmt.ExecContext(ctx, it.ObjectKey, it.AlbumName, it.Attempts, created, updated); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListPendingAlbumItems returns all object keys awaiting Immich album assignment.
func (s *Store) ListPendingAlbumItems(ctx context.Context) ([]PendingAlbumItem, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT object_key, album_name, attempts, created_at, updated_at
FROM pending_album_sync
ORDER BY album_name ASC, created_at ASC, object_key ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []PendingAlbumItem
	for rows.Next() {
		var (
			it      PendingAlbumItem
			created int64
			updated int64
		)
		if err := rows.Scan(&it.ObjectKey, &it.AlbumName, &it.Attempts, &created, &updated); err != nil {
			return nil, err
		}
		it.CreatedAt = time.Unix(created, 0).UTC()
		it.UpdatedAt = time.Unix(updated, 0).UTC()
		items = append(items, it)
	}
	return items, rows.Err()
}

// DeletePendingAlbumKeys removes object keys from the persistent album sync queue.
func (s *Store) DeletePendingAlbumKeys(ctx context.Context, objectKeys []string) error {
	if len(objectKeys) == 0 {
		return nil
	}
	const chunkSize = 500
	for start := 0; start < len(objectKeys); start += chunkSize {
		end := start + chunkSize
		if end > len(objectKeys) {
			end = len(objectKeys)
		}
		chunk := objectKeys[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, k := range chunk {
			placeholders[i] = "?"
			args[i] = k
		}
		query := `DELETE FROM pending_album_sync WHERE object_key IN (` + strings.Join(placeholders, ",") + `)`
		if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

// CountPendingAlbumItems returns the number of object keys currently awaiting Immich album assignment.
func (s *Store) CountPendingAlbumItems(ctx context.Context) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pending_album_sync`).Scan(&count)
	return count, err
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
