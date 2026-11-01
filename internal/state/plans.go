package state

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sean5446/smb-sync/internal/core"
)

const (
	PlanPending = "pending"
	PlanApplied = "applied"
)

// SavePlan writes a plan and its actions in one transaction.
func (d *DB) SavePlan(ctx context.Context, p *core.Plan) error {
	summary, err := json.Marshal(p.Summary)
	if err != nil {
		return err
	}

	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
INSERT INTO plans (id, mapping_id, subpath, created_at, status, options_json, summary_json)
VALUES (?,?,?,?,?,?,?)`,
		p.ID, p.MappingID, p.Subpath, p.CreatedAt, PlanPending, "{}", string(summary)); err != nil {
		return err
	}

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO plan_actions (plan_id, match_key, display_path, action, seq, bytes_total, status)
VALUES (?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, a := range p.Actions {
		if _, err := stmt.ExecContext(ctx, p.ID, a.MatchKey, a.DisplayPath,
			string(a.Action), a.Seq, a.BytesTotal, string(a.Status)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetPlan loads a plan with its actions in sequence order.
func (d *DB) GetPlan(ctx context.Context, id string) (*core.Plan, error) {
	p := &core.Plan{ID: id}
	var summary string
	err := d.db.QueryRowContext(ctx,
		`SELECT mapping_id, subpath, created_at, summary_json FROM plans WHERE id = ?`, id).
		Scan(&p.MappingID, &p.Subpath, &p.CreatedAt, &summary)
	if err != nil {
		return nil, fmt.Errorf("%w: plan %s", core.ErrNotFound, id)
	}
	if err := json.Unmarshal([]byte(summary), &p.Summary); err != nil {
		return nil, err
	}

	rows, err := d.db.QueryContext(ctx, `
SELECT match_key, display_path, action, seq, bytes_total, status
  FROM plan_actions WHERE plan_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var a core.PlanAction
		if err := rows.Scan(&a.MatchKey, &a.DisplayPath, &a.Action,
			&a.Seq, &a.BytesTotal, &a.Status); err != nil {
			return nil, err
		}
		p.Actions = append(p.Actions, a)
	}
	return p, rows.Err()
}

// PlanRef is a plan as listed.
type PlanRef struct {
	ID        string `json:"id"`
	MappingID int    `json:"mapping_id"`
	Subpath   string `json:"subpath,omitempty"`
	CreatedAt int64  `json:"created_at"`
	Status    string `json:"status"`
}

func (d *DB) ListPlans(ctx context.Context, mappingID int) ([]PlanRef, error) {
	query := `SELECT id, mapping_id, subpath, created_at, status FROM plans`
	var args []any
	if mappingID > 0 {
		query += ` WHERE mapping_id = ?`
		args = append(args, mappingID)
	}
	query += ` ORDER BY created_at DESC`

	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PlanRef
	for rows.Next() {
		var r PlanRef
		if err := rows.Scan(&r.ID, &r.MappingID, &r.Subpath, &r.CreatedAt, &r.Status); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
