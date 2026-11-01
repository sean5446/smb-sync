package transfer

import (
	"context"
	"fmt"
	"path"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/state"
)

// TrashDir is where deleted files go. Nothing in this app ever unlinks user
// data: a delete is a move, so an unwanted deletion is always recoverable
// until the user empties the trash themselves.
const TrashDir = ".sync-trash"

// trashPath is where a deleted file lands, namespaced by job so two runs
// cannot collide and so undo can find a whole job's worth of deletions.
func trashPath(jobID, rel string) string {
	return path.Join(TrashDir, jobID, rel)
}

// deletePath moves a file into the trash rather than removing it.
func (e *Engine) deletePath(ctx context.Context, dst core.Store, a core.PlanAction) error {
	rel := a.DisplayPath
	dest := trashPath(e.jobID, rel)

	info, err := dst.Stat(ctx, rel)
	if err != nil {
		if core.IsNotExist(err) {
			// Already gone. Record the intent as satisfied rather than failing:
			// the desired end state holds.
			return nil
		}
		return fmt.Errorf("reading %s before deleting: %w", rel, err)
	}

	// A directory delete only proceeds if it is empty. If something is in
	// there that the plan did not account for, skip it and say so rather than
	// removing a tree nobody asked to remove.
	if info.Kind == core.KindDir {
		children, lerr := dst.ListDir(ctx, rel)
		if lerr != nil {
			return fmt.Errorf("checking whether %s is empty: %w", rel, lerr)
		}
		if len(children) > 0 {
			return fmt.Errorf("directory %s is not empty (%d entries); not removing it", rel, len(children))
		}
		if err := dst.Remove(ctx, rel); err != nil {
			return fmt.Errorf("removing directory %s: %w", rel, err)
		}
		return e.DB.CommitDeleteJournal(ctx, 0, e.MappingID, a.MatchKey)
	}

	entry := &state.JournalEntry{
		MappingID: e.MappingID, JobID: e.jobID,
		MatchKey: a.MatchKey, DisplayPath: rel, Action: string(a.Action),
		Source: rel, Destination: dest,
		SourceSize: info.Size, SourceMTimeNS: info.MTimeNS,
	}
	if err := e.DB.BeginJournal(ctx, entry); err != nil {
		return err
	}

	e.emit(events.Event{Type: events.ScanProgress, Phase: events.PhaseDelete, Path: rel})

	if err := e.moveToTrash(ctx, dst, rel, dest); err != nil {
		_ = e.DB.FailJournal(ctx, entry.ID, err.Error())
		return err
	}
	return e.DB.CommitDeleteJournal(ctx, entry.ID, e.MappingID, a.MatchKey)
}

// toTrash moves an app-owned backup into the trash after a successful
// promotion, keeping it available for the undo window.
func (e *Engine) toTrash(ctx context.Context, dst core.Store, backup, originalRel string) error {
	return e.moveToTrash(ctx, dst, backup, trashPath(e.jobID, originalRel+".previous"))
}

func (e *Engine) moveToTrash(ctx context.Context, dst core.Store, rel, dest string) error {
	if parent := path.Dir(dest); parent != "." && parent != "/" {
		if err := dst.MkdirAll(ctx, parent); err != nil {
			return fmt.Errorf("creating trash directory: %w", err)
		}
	}
	if err := dst.Rename(ctx, rel, dest); err != nil {
		// A name collision in the trash must not lose the file; give it a
		// distinct name instead.
		alt := fmt.Sprintf("%s.%d", dest, time.Now().UnixNano())
		if rerr := dst.Rename(ctx, rel, alt); rerr != nil {
			return fmt.Errorf("moving %s to trash: %w", rel, err)
		}
	}
	return nil
}

// Restore moves a trashed file back to its original location, for undo.
func Restore(ctx context.Context, dst core.Store, entry state.JournalEntry) error {
	if entry.Destination == "" {
		return fmt.Errorf("journal entry %d has no trash location", entry.ID)
	}
	exists, err := core.Exists(ctx, dst, entry.Source)
	if err != nil {
		return err
	}
	if exists {
		// Something is at the original path again. Restoring would destroy it,
		// which is not what undo means.
		return fmt.Errorf("%s exists again; not overwriting it with the trashed copy at %s",
			entry.Source, entry.Destination)
	}
	if parent := path.Dir(entry.Source); parent != "." && parent != "/" {
		if err := dst.MkdirAll(ctx, parent); err != nil {
			return err
		}
	}
	return dst.Rename(ctx, entry.Destination, entry.Source)
}
