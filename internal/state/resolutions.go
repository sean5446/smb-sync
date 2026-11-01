package state

import (
	"context"
	"strings"

	"github.com/sean5446/smb-sync/internal/core"
)

func (d *DB) LoadResolutions(ctx context.Context, mappingID int, subpath string) (map[string]core.ResolutionRecord, error) {
	query := `SELECT match_key, resolution,
	                 COALESCE(local_size,0),  COALESCE(local_mtime_ns,0),
	                 COALESCE(remote_size,0), COALESCE(remote_mtime_ns,0), decided_at
	            FROM conflict_resolutions WHERE mapping_id = ?`
	args := []any{mappingID}
	if subpath = strings.Trim(subpath, "/"); subpath != "" {
		query += ` AND (match_key = ? OR match_key LIKE ? ESCAPE '\')`
		args = append(args, subpath, likePrefix(subpath)+"/%")
	}

	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]core.ResolutionRecord{}
	for rows.Next() {
		var r core.ResolutionRecord
		if err := rows.Scan(&r.MatchKey, &r.Resolution,
			&r.LocalSize, &r.LocalMTimeNS, &r.RemoteSize, &r.RemoteMTimeNS,
			&r.DecidedAt); err != nil {
			return nil, err
		}
		out[r.MatchKey] = r
	}
	return out, rows.Err()
}

func (d *DB) PutResolution(ctx context.Context, mappingID int, r core.ResolutionRecord) error {
	_, err := d.db.ExecContext(ctx, `
INSERT INTO conflict_resolutions (mapping_id, match_key, resolution,
  local_size, local_mtime_ns, remote_size, remote_mtime_ns, decided_at)
VALUES (?,?,?,?,?,?,?,?)
ON CONFLICT(mapping_id, match_key) DO UPDATE SET
  resolution=excluded.resolution,
  local_size=excluded.local_size, local_mtime_ns=excluded.local_mtime_ns,
  remote_size=excluded.remote_size, remote_mtime_ns=excluded.remote_mtime_ns,
  decided_at=excluded.decided_at`,
		mappingID, r.MatchKey, string(r.Resolution),
		r.LocalSize, r.LocalMTimeNS, r.RemoteSize, r.RemoteMTimeNS, r.DecidedAt)
	return err
}

func (d *DB) DeleteResolution(ctx context.Context, mappingID int, matchKey string) error {
	_, err := d.db.ExecContext(ctx,
		`DELETE FROM conflict_resolutions WHERE mapping_id = ? AND match_key = ?`,
		mappingID, matchKey)
	return err
}
