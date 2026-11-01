package transfer

import (
	"context"
	"fmt"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/state"
)

// Recovery reconciles journal rows left behind by an interrupted run.
//
// It runs before any new job is accepted. Every outcome here is derived from
// what is actually on disk, checked against what the journal says was in
// progress; where the two cannot be reconciled the path is quarantined and
// reported rather than guessed at. Guessing is how a recovery pass turns a
// recoverable interruption into data loss.
type Recovery struct {
	MappingID int
	Local     core.Store
	Remote    core.Store
	DB        *state.DB
}

// Outcome is what recovery did about one journal row.
type Outcome struct {
	JournalID int64  `json:"journal_id"`
	Path      string `json:"path"`
	WasStatus string `json:"was_status"`
	Action    string `json:"action"`
	Detail    string `json:"detail,omitempty"`
}

type RecoveryReport struct {
	Outcomes    []Outcome `json:"outcomes"`
	Quarantined []Outcome `json:"quarantined,omitempty"`
}

func (r *RecoveryReport) Empty() bool {
	return len(r.Outcomes) == 0 && len(r.Quarantined) == 0
}

// Run reconciles every non-terminal journal row.
//
// It is idempotent: running it twice produces the same end state, because each
// decision is made from the filesystem rather than from a step counter.
func (rec *Recovery) Run(ctx context.Context) (*RecoveryReport, error) {
	rows, err := rec.DB.OpenJournal(ctx, rec.MappingID)
	if err != nil {
		return nil, err
	}

	rep := &RecoveryReport{}
	for _, row := range rows {
		out, err := rec.one(ctx, row)
		if err != nil {
			rep.Quarantined = append(rep.Quarantined, Outcome{
				JournalID: row.ID, Path: row.DisplayPath, WasStatus: row.Status,
				Action: "quarantined", Detail: err.Error(),
			})
			// Left non-terminal on purpose: a row recovery could not settle
			// must keep showing up until a human looks at it.
			continue
		}
		rep.Outcomes = append(rep.Outcomes, out)
	}
	return rep, nil
}

func (rec *Recovery) one(ctx context.Context, row state.JournalEntry) (Outcome, error) {
	dst := rec.store(row.Source, row.Action)
	if dst == nil {
		return Outcome{}, fmt.Errorf("cannot tell which side %q refers to", row.Source)
	}
	out := Outcome{JournalID: row.ID, Path: row.DisplayPath, WasStatus: row.Status}

	switch row.Status {
	case state.JournalStarted, state.JournalStaged:
		// The destination was never touched: only a partial or complete
		// staging file may exist beside it. Removing it loses nothing, because
		// the source is still there to copy again.
		if row.StagePath != "" {
			if err := dst.Remove(ctx, row.StagePath); err != nil && !core.IsNotExist(err) {
				return out, fmt.Errorf("removing staging file %s: %w", row.StagePath, err)
			}
		}
		if err := rec.DB.FailJournal(ctx, row.ID, "interrupted before the destination was modified"); err != nil {
			return out, err
		}
		out.Action = "discarded staging file"
		out.Detail = "the destination was never modified"
		return out, nil

	case state.JournalBackedUp:
		// The dangerous state: the target was moved aside and the staged file
		// had not yet taken its place, so right now nothing is at the target
		// name. Either finish the swap or put the original back.
		return rec.finishOrRestore(ctx, dst, row, out)

	case state.JournalPromoted:
		// The new content is already in place; only bookkeeping is missing.
		info, err := dst.Stat(ctx, row.DisplayPath)
		if err != nil {
			return out, fmt.Errorf("reading promoted file %s: %w", row.DisplayPath, err)
		}
		if err := rec.DB.CommitJournal(ctx, row.ID, rec.MappingID,
			baselineFromInfo(row.MatchKey, row.DisplayPath, info)); err != nil {
			return out, err
		}
		if row.BackupPath != "" {
			_ = moveAside(ctx, dst, row.BackupPath, trashPath(row.JobID, row.DisplayPath+".previous"))
		}
		out.Action = "completed bookkeeping"
		out.Detail = "the new content was already in place"
		return out, nil

	default:
		return out, fmt.Errorf("unexpected journal status %q", row.Status)
	}
}

// finishOrRestore resolves the backed-up state.
//
// Preference order: if a complete staging file exists, finish the promotion
// the interrupted run intended. Otherwise restore the backup, because leaving
// the target absent is the one outcome that is definitely wrong.
func (rec *Recovery) finishOrRestore(ctx context.Context, dst core.Store,
	row state.JournalEntry, out Outcome) (Outcome, error) {

	targetThere, err := core.Exists(ctx, dst, row.DisplayPath)
	if err != nil {
		return out, err
	}
	if targetThere {
		// Someone or something already put a file back at the target name.
		// Touching it is not recovery's business; record and move on.
		if err := rec.DB.FailJournal(ctx, row.ID,
			"target already present at recovery time; left as found"); err != nil {
			return out, err
		}
		out.Action = "left as found"
		out.Detail = "a file was already at the target path"
		return out, nil
	}

	staged, serr := dst.Stat(ctx, row.StagePath)
	complete := serr == nil && staged.Size == row.SourceSize && row.SourceSize > 0

	if complete {
		if err := dst.Rename(ctx, row.StagePath, row.DisplayPath); err != nil {
			return out, fmt.Errorf("promoting staged file: %w", err)
		}
		info, err := dst.Stat(ctx, row.DisplayPath)
		if err != nil {
			return out, err
		}
		if err := rec.DB.CommitJournal(ctx, row.ID, rec.MappingID,
			baselineFromInfo(row.MatchKey, row.DisplayPath, info)); err != nil {
			return out, err
		}
		if row.BackupPath != "" {
			_ = moveAside(ctx, dst, row.BackupPath, trashPath(row.JobID, row.DisplayPath+".previous"))
		}
		out.Action = "finished the interrupted promotion"
		out.Detail = "the staged copy was complete"
		return out, nil
	}

	// No usable staging file: the original must come back.
	if row.BackupPath == "" {
		return out, fmt.Errorf("no staged copy and no recorded backup; %s is missing", row.DisplayPath)
	}
	backupThere, err := core.Exists(ctx, dst, row.BackupPath)
	if err != nil {
		return out, err
	}
	if !backupThere {
		return out, fmt.Errorf("neither a complete staged copy nor the backup %s exists for %s",
			row.BackupPath, row.DisplayPath)
	}
	if err := dst.Rename(ctx, row.BackupPath, row.DisplayPath); err != nil {
		return out, fmt.Errorf("restoring backup for %s: %w", row.DisplayPath, err)
	}
	if row.StagePath != "" {
		_ = dst.Remove(ctx, row.StagePath)
	}
	if err := rec.DB.FailJournal(ctx, row.ID,
		"interrupted mid-replace; the original was restored"); err != nil {
		return out, err
	}
	out.Action = "restored the original"
	out.Detail = "the staged copy was incomplete"
	return out, nil
}

// store maps the recorded side back to a Store.
func (rec *Recovery) store(side, action string) core.Store {
	switch core.Action(action) {
	case core.ActionCopyToRemote, core.ActionDeleteRemote:
		return rec.Remote
	case core.ActionCopyToLocal, core.ActionDeleteLocal:
		return rec.Local
	}
	switch core.Side(side) {
	case core.SideLocal:
		return rec.Local
	case core.SideRemote:
		return rec.Remote
	}
	return nil
}

func moveAside(ctx context.Context, dst core.Store, from, to string) error {
	if from == "" {
		return nil
	}
	if exists, err := core.Exists(ctx, dst, from); err != nil || !exists {
		return err
	}
	if parent := parentDir(to); parent != "" {
		if err := dst.MkdirAll(ctx, parent); err != nil {
			return err
		}
	}
	return dst.Rename(ctx, from, to)
}

func parentDir(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			return p[:i]
		}
	}
	return ""
}

func baselineFromInfo(matchKey, rel string, info core.DirEntry) *core.BaselineEntry {
	now := time.Now().UnixNano()
	return &core.BaselineEntry{
		MatchKey:          matchKey,
		LocalDisplayPath:  rel,
		LocalKind:         core.KindFile,
		LocalSize:         info.Size,
		LocalMTimeNS:      info.MTimeNS,
		RemoteDisplayPath: rel,
		RemoteKind:        core.KindFile,
		RemoteSize:        info.Size,
		RemoteMTimeNS:     info.MTimeNS,
		SyncedAt:          now,
	}
}
