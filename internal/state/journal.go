package state

import (
	"context"
	"database/sql"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
)

// Journal statuses trace a copy through the staging sequence.
//
// Each value is the state the filesystem is actually in, not a step that was
// attempted, because recovery reads these to decide what to do. The order
// matters: a row is advanced only after the corresponding filesystem operation
// has returned successfully, so the recorded state is never ahead of reality.
const (
	// JournalStarted: nothing has been written. The destination is untouched.
	JournalStarted = "started"
	// JournalStaged: the staging file is complete and verified. The target, if
	// any, is still the original.
	JournalStaged = "staged"
	// JournalBackedUp: the existing target has been renamed aside. The target
	// name currently has nothing at it. This is the only window where the
	// destination is briefly absent, and it is why the journal exists.
	JournalBackedUp = "backed_up"
	// JournalPromoted: the staging file now sits at the target name. Only
	// cleanup of the backup remains.
	JournalPromoted = "promoted"
	// JournalCommitted: done, baseline updated, backup trashed.
	JournalCommitted = "committed"
	// JournalTrashed: a delete moved the file into the app trash.
	JournalTrashed = "trashed"
	JournalFailed  = "failed"
)

// Terminal reports whether a status needs no recovery.
func Terminal(status string) bool {
	return status == JournalCommitted || status == JournalFailed || status == JournalTrashed
}

type JournalEntry struct {
	ID          int64  `json:"id"`
	MappingID   int    `json:"mapping_id"`
	JobID       string `json:"job_id"`
	MatchKey    string `json:"match_key"`
	DisplayPath string `json:"display_path"`
	Action      string `json:"action"`
	Source      string `json:"source,omitempty"`
	Destination string `json:"destination,omitempty"`
	StagePath   string `json:"stage_path,omitempty"`
	BackupPath  string `json:"backup_path,omitempty"`

	// SourceSize and SourceMTimeNS are recorded before any bytes move, so a
	// resumed copy can prove the source has not changed underneath it.
	// Resuming into a changed source produces a file that is half old and half
	// new and still passes a size check.
	SourceSize    int64 `json:"source_size"`
	SourceMTimeNS int64 `json:"source_mtime_ns"`

	BytesDone  int64  `json:"bytes_done"`
	BytesTotal int64  `json:"bytes_total"`
	Status     string `json:"status"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at,omitempty"`
	Error      string `json:"error,omitempty"`
}

// BeginJournal records an operation before it starts.
func (d *DB) BeginJournal(ctx context.Context, e *JournalEntry) error {
	e.StartedAt = time.Now().UnixNano()
	e.Status = JournalStarted
	res, err := d.db.ExecContext(ctx, `
INSERT INTO journal (mapping_id, job_id, match_key, display_path, action,
  source, destination, stage_path, backup_path,
  source_size, source_mtime_ns, bytes_done, bytes_total, status, started_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.MappingID, e.JobID, e.MatchKey, e.DisplayPath, e.Action,
		e.Source, e.Destination, e.StagePath, e.BackupPath,
		e.SourceSize, e.SourceMTimeNS, 0, e.BytesTotal, e.Status, e.StartedAt)
	if err != nil {
		return err
	}
	e.ID, err = res.LastInsertId()
	return err
}

// AdvanceJournal moves a row to a new status.
//
// It is called only after the corresponding filesystem operation succeeded, so
// the journal never claims more progress than the disk actually has.
func (d *DB) AdvanceJournal(ctx context.Context, id int64, status string, bytesDone int64) error {
	_, err := d.db.ExecContext(ctx,
		`UPDATE journal SET status = ?, bytes_done = ? WHERE id = ?`, status, bytesDone, id)
	return err
}

// SetJournalPaths records the staging and backup names once chosen.
func (d *DB) SetJournalPaths(ctx context.Context, id int64, stage, backup string) error {
	_, err := d.db.ExecContext(ctx,
		`UPDATE journal SET stage_path = ?, backup_path = ? WHERE id = ?`, stage, backup, id)
	return err
}

// FailJournal marks a row failed with a reason.
func (d *DB) FailJournal(ctx context.Context, id int64, cause string) error {
	_, err := d.db.ExecContext(ctx,
		`UPDATE journal SET status = ?, error = ?, finished_at = ? WHERE id = ?`,
		JournalFailed, cause, time.Now().UnixNano(), id)
	return err
}

// CommitJournal marks an operation done and updates the baseline in the SAME
// transaction.
//
// These must be atomic together. A crash between them would leave the baseline
// claiming a sync that did not happen, which on the next run looks like the
// other side changed and silently overwrites it. Passing a nil baseline entry
// commits the journal alone, which is what a delete does.
func (d *DB) CommitJournal(ctx context.Context, id int64, mappingID int, b *core.BaselineEntry) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`UPDATE journal SET status = ?, finished_at = ? WHERE id = ?`,
		JournalCommitted, time.Now().UnixNano(), id); err != nil {
		return err
	}

	if b != nil {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO baseline (mapping_id, match_key,
  local_display_path, local_kind, local_size, local_mtime_ns,
  remote_display_path, remote_kind, remote_size, remote_mtime_ns, synced_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(mapping_id, match_key) DO UPDATE SET
  local_display_path=excluded.local_display_path, local_kind=excluded.local_kind,
  local_size=excluded.local_size, local_mtime_ns=excluded.local_mtime_ns,
  remote_display_path=excluded.remote_display_path, remote_kind=excluded.remote_kind,
  remote_size=excluded.remote_size, remote_mtime_ns=excluded.remote_mtime_ns,
  synced_at=excluded.synced_at`,
			mappingID, b.MatchKey,
			b.LocalDisplayPath, string(b.LocalKind), b.LocalSize, b.LocalMTimeNS,
			b.RemoteDisplayPath, string(b.RemoteKind), b.RemoteSize, b.RemoteMTimeNS,
			b.SyncedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CommitDeleteJournal marks a delete done and removes the baseline row in one
// transaction, for the same atomicity reason as CommitJournal.
func (d *DB) CommitDeleteJournal(ctx context.Context, id int64, mappingID int, matchKey string) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`UPDATE journal SET status = ?, finished_at = ? WHERE id = ?`,
		JournalTrashed, time.Now().UnixNano(), id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM baseline WHERE mapping_id = ? AND match_key = ?`,
		mappingID, matchKey); err != nil {
		return err
	}
	return tx.Commit()
}

// OpenJournal returns rows that are not in a terminal state: the work recovery
// has to reconcile.
func (d *DB) OpenJournal(ctx context.Context, mappingID int) ([]JournalEntry, error) {
	query := `SELECT id, mapping_id, COALESCE(job_id,''), match_key, display_path, action,
	                 COALESCE(source,''), COALESCE(destination,''),
	                 COALESCE(stage_path,''), COALESCE(backup_path,''),
	                 COALESCE(source_size,0), COALESCE(source_mtime_ns,0),
	                 bytes_done, COALESCE(bytes_total,0), status, started_at,
	                 COALESCE(finished_at,0), COALESCE(error,'')
	            FROM journal
	           WHERE status NOT IN (?,?,?)`
	args := []any{JournalCommitted, JournalFailed, JournalTrashed}
	if mappingID > 0 {
		query += ` AND mapping_id = ?`
		args = append(args, mappingID)
	}
	query += ` ORDER BY id`
	return d.queryJournal(ctx, query, args...)
}

// ListJournal returns recent history, newest first.
func (d *DB) ListJournal(ctx context.Context, mappingID, limit int) ([]JournalEntry, error) {
	if limit <= 0 {
		limit = 50
	}
	query := `SELECT id, mapping_id, COALESCE(job_id,''), match_key, display_path, action,
	                 COALESCE(source,''), COALESCE(destination,''),
	                 COALESCE(stage_path,''), COALESCE(backup_path,''),
	                 COALESCE(source_size,0), COALESCE(source_mtime_ns,0),
	                 bytes_done, COALESCE(bytes_total,0), status, started_at,
	                 COALESCE(finished_at,0), COALESCE(error,'')
	            FROM journal`
	var args []any
	if mappingID > 0 {
		query += ` WHERE mapping_id = ?`
		args = append(args, mappingID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	return d.queryJournal(ctx, query, args...)
}

// GetJournal loads one row by id.
func (d *DB) GetJournal(ctx context.Context, id int64) (*JournalEntry, error) {
	rows, err := d.queryJournal(ctx, `
SELECT id, mapping_id, COALESCE(job_id,''), match_key, display_path, action,
       COALESCE(source,''), COALESCE(destination,''),
       COALESCE(stage_path,''), COALESCE(backup_path,''),
       COALESCE(source_size,0), COALESCE(source_mtime_ns,0),
       bytes_done, COALESCE(bytes_total,0), status, started_at,
       COALESCE(finished_at,0), COALESCE(error,'')
  FROM journal WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return &rows[0], nil
}

func (d *DB) queryJournal(ctx context.Context, query string, args ...any) ([]JournalEntry, error) {
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []JournalEntry
	for rows.Next() {
		var e JournalEntry
		if err := rows.Scan(&e.ID, &e.MappingID, &e.JobID, &e.MatchKey, &e.DisplayPath,
			&e.Action, &e.Source, &e.Destination, &e.StagePath, &e.BackupPath,
			&e.SourceSize, &e.SourceMTimeNS, &e.BytesDone, &e.BytesTotal,
			&e.Status, &e.StartedAt, &e.FinishedAt, &e.Error); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// FindResumable returns the most recent non-terminal journal row for a staging
// path, which is what proves where an orphaned staging file came from.
//
// excludeID is the journal row for the operation currently being attempted.
// It must be excluded: that row is written before the copy begins and records
// the *current* source, so without this filter every copy would find its own
// row, conclude that an unrelated orphaned staging file is a valid prefix of
// the new source, and append to it. The result is a file of exactly the right
// size made of two different files' bytes.
//
// Without any other matching row there is no evidence of what the staging file
// contains, and the only safe answer is to start over.
func (d *DB) FindResumable(ctx context.Context, mappingID int, stagePath string, excludeID int64) (*JournalEntry, error) {
	rows, err := d.queryJournal(ctx, `
SELECT id, mapping_id, COALESCE(job_id,''), match_key, display_path, action,
       COALESCE(source,''), COALESCE(destination,''),
       COALESCE(stage_path,''), COALESCE(backup_path,''),
       COALESCE(source_size,0), COALESCE(source_mtime_ns,0),
       bytes_done, COALESCE(bytes_total,0), status, started_at,
       COALESCE(finished_at,0), COALESCE(error,'')
  FROM journal
 WHERE mapping_id = ? AND stage_path = ? AND id <> ?
 ORDER BY id DESC LIMIT 1`, mappingID, stagePath, excludeID)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}
