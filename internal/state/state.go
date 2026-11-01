// Package state is the persistent store: baseline, conflict resolutions,
// plans, jobs, and the journal.
//
// Scans are deliberately NOT stored. Measurement showed scan cost is one round
// trip per directory (~220/sec against this server), so a cached scan would
// serve stale data to a user who opened the app precisely because they expect
// something changed. See PLAN.md, "Why there is no snapshot cache".
//
// What lives here is what must survive for correctness, not for speed.
package state

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/sean5446/smb-sync/internal/core"
)

type DB struct {
	db   *sql.DB
	path string
}

// DefaultPath is the per-user database location.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "smb-sync", "state.db"), nil
}

// Open opens the database and applies any outstanding migrations.
func Open(path string) (*DB, error) {
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return nil, err
		}
		path = p
	}
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
	}

	// WAL lets the CLI and a UI read concurrently; busy_timeout turns a brief
	// lock collision into a short wait instead of an immediate error.
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// modernc's driver is not safe to use from many connections against one
	// file in this mode; one writer keeps semantics simple and predictable.
	sqldb.SetMaxOpenConns(1)

	d := &DB{db: sqldb, path: path}
	if err := d.migrate(context.Background()); err != nil {
		sqldb.Close()
		return nil, err
	}
	return d, nil
}

func (d *DB) Close() error { return d.db.Close() }
func (d *DB) Path() string { return d.path }

// migrate applies outstanding migrations in order, each in its own transaction.
func (d *DB) migrate(ctx context.Context) error {
	var current int
	row := d.db.QueryRowContext(ctx,
		`SELECT version FROM schema_version ORDER BY version DESC LIMIT 1`)
	if err := row.Scan(&current); err != nil {
		// No schema_version table yet: a fresh database, version 0.
		current = 0
	}

	if current > len(migrations) {
		return fmt.Errorf(
			"database at %s is version %d but this binary understands %d; upgrade the app rather than risking the data",
			d.path, current, len(migrations))
	}

	for i := current; i < len(migrations); i++ {
		tx, err := d.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_version (version, applied_at) VALUES (?, ?)`,
			i+1, time.Now().UnixNano()); err != nil {
			tx.Rollback()
			return fmt.Errorf("recording migration %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (d *DB) Version(ctx context.Context) (int, error) {
	var v int
	err := d.db.QueryRowContext(ctx,
		`SELECT version FROM schema_version ORDER BY version DESC LIMIT 1`).Scan(&v)
	return v, err
}

// LoadBaseline returns the baseline for a mapping, optionally scoped to a
// subtree.
//
// Scoping is not an optimization here, it is required for correctness. A scan
// limited to "Movies" compared against the *whole* baseline would see every
// path outside Movies as present in the baseline and missing from both sides,
// and classify the entire rest of the library as deleted. The scope of the
// baseline must always match the scope of the scan.
func (d *DB) LoadBaseline(ctx context.Context, mappingID int, subpath string) (map[string]core.BaselineEntry, error) {
	query := `SELECT match_key,
	                 COALESCE(local_display_path,''),  COALESCE(local_kind,''),
	                 COALESCE(local_size,0),           COALESCE(local_mtime_ns,0),
	                 COALESCE(remote_display_path,''), COALESCE(remote_kind,''),
	                 COALESCE(remote_size,0),          COALESCE(remote_mtime_ns,0),
	                 synced_at
	            FROM baseline WHERE mapping_id = ?`
	args := []any{mappingID}

	if subpath = strings.Trim(subpath, "/"); subpath != "" {
		// The subtree root itself plus everything beneath it. LIKE is given an
		// explicit escape so a path containing % or _ cannot widen the match.
		query += ` AND (match_key = ? OR match_key LIKE ? ESCAPE '\')`
		args = append(args, subpath, likePrefix(subpath)+"/%")
	}

	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]core.BaselineEntry{}
	for rows.Next() {
		var b core.BaselineEntry
		if err := rows.Scan(&b.MatchKey,
			&b.LocalDisplayPath, &b.LocalKind, &b.LocalSize, &b.LocalMTimeNS,
			&b.RemoteDisplayPath, &b.RemoteKind, &b.RemoteSize, &b.RemoteMTimeNS,
			&b.SyncedAt); err != nil {
			return nil, err
		}
		out[b.MatchKey] = b
	}
	return out, rows.Err()
}

// likePrefix escapes the LIKE wildcards in a literal path prefix.
func likePrefix(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// PutBaseline inserts or replaces baseline rows in one transaction.
func (d *DB) PutBaseline(ctx context.Context, mappingID int, entries []core.BaselineEntry) error {
	if len(entries) == 0 {
		return nil
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO baseline (mapping_id, match_key,
  local_display_path, local_kind, local_size, local_mtime_ns,
  remote_display_path, remote_kind, remote_size, remote_mtime_ns, synced_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(mapping_id, match_key) DO UPDATE SET
  local_display_path=excluded.local_display_path,
  local_kind=excluded.local_kind,
  local_size=excluded.local_size,
  local_mtime_ns=excluded.local_mtime_ns,
  remote_display_path=excluded.remote_display_path,
  remote_kind=excluded.remote_kind,
  remote_size=excluded.remote_size,
  remote_mtime_ns=excluded.remote_mtime_ns,
  synced_at=excluded.synced_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, b := range entries {
		if _, err := stmt.ExecContext(ctx, mappingID, b.MatchKey,
			b.LocalDisplayPath, string(b.LocalKind), b.LocalSize, b.LocalMTimeNS,
			b.RemoteDisplayPath, string(b.RemoteKind), b.RemoteSize, b.RemoteMTimeNS,
			b.SyncedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteBaseline removes rows by match key.
func (d *DB) DeleteBaseline(ctx context.Context, mappingID int, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx,
		`DELETE FROM baseline WHERE mapping_id = ? AND match_key = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, k := range keys {
		if _, err := stmt.ExecContext(ctx, mappingID, k); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ClearBaseline drops a mapping's entire baseline.
//
// This is destructive in a quiet way: afterwards the next comparison cannot
// distinguish a deletion from an addition, so callers must confirm first.
func (d *DB) ClearBaseline(ctx context.Context, mappingID int) error {
	_, err := d.db.ExecContext(ctx, `DELETE FROM baseline WHERE mapping_id = ?`, mappingID)
	return err
}

// BaselineCount reports how many paths a mapping has recorded.
func (d *DB) BaselineCount(ctx context.Context, mappingID int) (int, error) {
	var n int
	err := d.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM baseline WHERE mapping_id = ?`, mappingID).Scan(&n)
	return n, err
}

// MappingIDs lists mappings that have baseline rows, used to spot orphans when
// a mapping is deleted from the config.
func (d *DB) MappingIDs(ctx context.Context) ([]int, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT DISTINCT mapping_id FROM baseline ORDER BY mapping_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// FileSize reports the database size on disk, for doctor.
func (d *DB) FileSize() int64 {
	fi, err := os.Stat(d.path)
	if err != nil {
		return 0
	}
	return fi.Size()
}
