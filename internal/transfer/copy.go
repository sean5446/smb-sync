package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/state"
)

// copyBufferSize is a compromise: large enough that SMB round trips are not
// the bottleneck, small enough that cancellation is checked often and memory
// stays bounded regardless of file size.
const copyBufferSize = 1 << 20 // 1 MiB

// safetyMargin is the headroom required beyond the file itself, per PLAN.md:
// max(64 MiB, min(1% of the file, 1 GiB)).
func safetyMargin(size int64) int64 {
	onePercent := size / 100
	if onePercent > 1<<30 {
		onePercent = 1 << 30
	}
	if onePercent < 64<<20 {
		return 64 << 20
	}
	return onePercent
}

// copyFile moves one file from src to dst using the staging sequence.
//
// The invariant throughout: the destination's existing content is never
// destroyed until a complete, verified replacement exists beside it. Every step
// is journalled before the next begins, so a crash at any point leaves a state
// recovery can reason about rather than a half-written file.
func (e *Engine) copyFile(ctx context.Context, src, dst core.Store, a core.PlanAction, srcSide core.Side) error {
	rel := a.DisplayPath

	// Read the source now, not from the plan: the plan may be minutes old and
	// the file may have changed. These values go in the journal and are what a
	// resume later checks against.
	srcInfo, err := src.Stat(ctx, rel)
	if err != nil {
		return fmt.Errorf("reading source %s: %w", rel, err)
	}
	if srcInfo.Kind != core.KindFile {
		return fmt.Errorf("source %s is not a regular file", rel)
	}

	if err := e.checkSpace(ctx, dst, srcInfo.Size); err != nil {
		// Refused before the destination was touched, which is the whole point
		// of checking first.
		return err
	}

	stage := stageName(rel, e.jobID, 0)
	backup := backupName(rel, e.jobID, 0)

	entry := &state.JournalEntry{
		MappingID: e.MappingID, JobID: e.jobID,
		MatchKey: a.MatchKey, DisplayPath: rel, Action: string(a.Action),
		Source: string(srcSide), Destination: rel,
		StagePath: stage, BackupPath: backup,
		SourceSize: srcInfo.Size, SourceMTimeNS: srcInfo.MTimeNS,
		BytesTotal: srcInfo.Size,
	}
	if err := e.DB.BeginJournal(ctx, entry); err != nil {
		return err
	}

	if err := e.runCopy(ctx, src, dst, rel, stage, backup, srcInfo, entry); err != nil {
		e.cleanupFailed(ctx, dst, stage, entry)
		_ = e.DB.FailJournal(ctx, entry.ID, err.Error())
		return err
	}
	return nil
}

func (e *Engine) runCopy(ctx context.Context, src, dst core.Store, rel, stage, backup string,
	srcInfo core.DirEntry, entry *state.JournalEntry) error {

	// Parent must exist before the staging file can be created beside the
	// target. A plan orders directory creation first, but a copy whose parent
	// was created in an earlier run still needs this.
	if parent := path.Dir(rel); parent != "." && parent != "/" {
		if err := dst.MkdirAll(ctx, parent); err != nil {
			return fmt.Errorf("creating %s: %w", parent, err)
		}
	}

	written, sum, err := e.stream(ctx, src, dst, rel, stage, srcInfo, entry.ID)
	if err != nil {
		return err
	}

	// Verify the staged file before anything irreversible happens. A size
	// mismatch here is caught while the original target is still intact.
	staged, err := dst.Stat(ctx, stage)
	if err != nil {
		return fmt.Errorf("staged file vanished: %w", err)
	}
	if staged.Size != srcInfo.Size {
		return fmt.Errorf("staged %s is %d bytes, source is %d", rel, staged.Size, srcInfo.Size)
	}
	if e.Verify && sum != "" {
		e.emit(events.Event{Type: events.ScanProgress, Phase: events.PhaseVerify, Path: rel})
		if err := e.verifyStaged(ctx, dst, stage, sum); err != nil {
			return err
		}
	}
	if err := e.DB.AdvanceJournal(ctx, entry.ID, state.JournalStaged, written); err != nil {
		return err
	}

	// Preserve the source timestamp on the staged file, before promotion, so
	// the target never briefly carries the wrong mtime and look modified to a
	// concurrent scan.
	if err := dst.Chtimes(ctx, stage, srcInfo.MTimeNS); err != nil {
		// Not fatal: the file is correct, it will just compare as modified
		// next time. Worth reporting, not worth discarding the transfer.
		e.emit(events.Event{Type: events.ScanError, Phase: events.PhaseCopy, Path: rel,
			Error: fmt.Sprintf("could not preserve mtime: %v", err)})
	}

	return e.promote(ctx, dst, rel, stage, backup, srcInfo, entry, written)
}

// promote swaps the staged file into place.
//
// This is the only sequence that can lose data, so each step is journalled
// before the next: back up the target, put the staged file at the target name,
// then clean up. Recovery knows what to do from whichever state it finds.
func (e *Engine) promote(ctx context.Context, dst core.Store, rel, stage, backup string,
	srcInfo core.DirEntry, entry *state.JournalEntry, written int64) error {

	e.emit(events.Event{Type: events.ScanProgress, Phase: events.PhaseReplace, Path: rel})

	exists, err := core.Exists(ctx, dst, rel)
	if err != nil {
		// Could not tell. Refuse rather than assume absent, because assuming
		// absent means promoting over a file with no backup.
		return fmt.Errorf("cannot determine whether %s exists: %w", rel, err)
	}

	if exists {
		if err := dst.Rename(ctx, rel, backup); err != nil {
			return fmt.Errorf("backing up %s: %w", rel, err)
		}
		if err := e.DB.AdvanceJournal(ctx, entry.ID, state.JournalBackedUp, written); err != nil {
			return err
		}
	}

	if err := dst.Rename(ctx, stage, rel); err != nil {
		// Promotion failed with the target already moved aside. Put it back
		// rather than leaving a hole where the user's file was.
		if exists {
			if rerr := dst.Rename(ctx, backup, rel); rerr != nil {
				return fmt.Errorf("promoting %s failed (%v) AND restoring the backup failed (%v); "+
					"the original is at %s", rel, err, rerr, backup)
			}
		}
		return fmt.Errorf("promoting %s: %w", rel, err)
	}
	if err := e.DB.AdvanceJournal(ctx, entry.ID, state.JournalPromoted, written); err != nil {
		return err
	}

	// The destination now holds the new content. Record that in the baseline
	// atomically with marking the journal row done.
	if err := e.DB.CommitJournal(ctx, entry.ID, e.MappingID, e.baselineFor(entry.MatchKey, rel, srcInfo)); err != nil {
		return err
	}

	if exists {
		e.emit(events.Event{Type: events.ScanProgress, Phase: events.PhaseCleanup, Path: rel})
		if err := e.toTrash(ctx, dst, backup, rel); err != nil {
			// The transfer succeeded; only cleanup failed. Report it and leave
			// the backup in place rather than failing a completed operation.
			e.emit(events.Event{Type: events.ScanError, Phase: events.PhaseCleanup, Path: rel,
				Error: fmt.Sprintf("could not move backup to trash: %v", err)})
		}
	}
	return nil
}

// stream copies bytes, resuming where it safely can.
func (e *Engine) stream(ctx context.Context, src, dst core.Store, rel, stage string,
	srcInfo core.DirEntry, journalID int64) (int64, string, error) {

	offset := e.resumeOffset(ctx, dst, stage, srcInfo, journalID)

	in, err := src.Open(ctx, rel, offset)
	if err != nil {
		return 0, "", fmt.Errorf("opening source %s: %w", rel, err)
	}
	defer in.Close()

	out, err := dst.Create(ctx, stage, offset > 0)
	if err != nil {
		return 0, "", fmt.Errorf("creating staging file: %w", err)
	}

	var h hash.Hash
	if e.Verify && offset == 0 {
		// Only hash a copy started from the beginning. A resumed copy would
		// need the hash state from the previous run, which is not persisted,
		// and a hash over part of a file is worse than none.
		h = sha256.New()
	}

	written, err := e.pump(ctx, in, out, h, offset, srcInfo.Size, rel)
	if cerr := out.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("closing staging file: %w", cerr)
	}
	if err != nil {
		return written, "", err
	}
	if h != nil {
		return written, hex.EncodeToString(h.Sum(nil)), nil
	}
	return written, "", nil
}

// pump is the byte loop: bounded buffer, cancellation between chunks,
// throttled progress, and a stall watchdog driven by actual bytes moved.
func (e *Engine) pump(ctx context.Context, in io.Reader, out io.Writer, h hash.Hash,
	offset, total int64, rel string) (int64, error) {

	buf := make([]byte, copyBufferSize)
	done := offset
	lastProgress := time.Now()
	lastEmit := time.Time{}

	for {
		select {
		case <-ctx.Done():
			return done, ctx.Err()
		default:
		}

		n, rerr := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return done, fmt.Errorf("writing %s: %w", rel, werr)
			}
			if h != nil {
				h.Write(buf[:n])
			}
			done += int64(n)
			e.rate.add(int64(n))
			lastProgress = time.Now()

			if time.Since(lastEmit) > 250*time.Millisecond {
				lastEmit = time.Now()
				e.emit(events.Event{
					Type: events.ScanProgress, Phase: events.PhaseCopy, Path: rel,
					BytesDone: done, FilesDone: e.filesDone,
				})
			}
		}

		if rerr == io.EOF {
			return done, nil
		}
		if rerr != nil {
			return done, fmt.Errorf("reading %s: %w", rel, rerr)
		}

		// A copy that moves no bytes for the stall budget is broken, however
		// healthy the connection looks. This is the watchdog that turns a dead
		// transfer into an error instead of an indefinite wait.
		if time.Since(lastProgress) > e.Timeouts.TransferStall {
			return done, fmt.Errorf("%w: no bytes moved for %s while copying %s",
				core.ErrStalled, e.Timeouts.TransferStall, rel)
		}
	}
}

// resumeOffset decides whether an existing staging file can be continued.
//
// Resuming is only safe if the source is byte-for-byte what it was when the
// interrupted copy started. Otherwise the result is half old content and half
// new, at exactly the right size to pass every check — silent corruption that
// looks like success. When in any doubt this returns 0 and the copy restarts.
func (e *Engine) resumeOffset(ctx context.Context, dst core.Store, stage string, srcInfo core.DirEntry, journalID int64) int64 {
	staged, err := dst.Stat(ctx, stage)
	if err != nil || staged.Size <= 0 {
		return 0
	}
	if staged.Size > srcInfo.Size {
		// Longer than the source: this staging file belongs to something else.
		return 0
	}

	prior, err := e.DB.FindResumable(ctx, e.MappingID, stage, journalID)
	if err != nil || prior == nil {
		// No journal record of how this file got here, so nothing proves what
		// it contains.
		return 0
	}
	if prior.SourceSize != srcInfo.Size || prior.SourceMTimeNS != srcInfo.MTimeNS {
		e.emit(events.Event{Type: events.ScanProgress, Phase: events.PhaseCopy,
			Message: "source changed since the interrupted copy; restarting from the beginning"})
		return 0
	}
	return staged.Size
}

func (e *Engine) verifyStaged(ctx context.Context, dst core.Store, stage, want string) error {
	r, err := dst.Open(ctx, stage, 0)
	if err != nil {
		return fmt.Errorf("reopening staged file to verify: %w", err)
	}
	defer r.Close()

	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return fmt.Errorf("verifying staged file: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("verification failed: staged file hashes to %s, expected %s", got[:16], want[:16])
	}
	return nil
}

// checkSpace refuses a copy that cannot fit, before the destination is touched.
func (e *Engine) checkSpace(ctx context.Context, dst core.Store, size int64) error {
	_, free, err := dst.Statfs(ctx)
	if err != nil {
		// Unknown free space is not permission to proceed. The one thing worse
		// than refusing is filling the destination and corrupting whatever was
		// mid-write elsewhere.
		return fmt.Errorf("cannot determine free space on the destination: %w", err)
	}

	need := size + safetyMargin(size)
	// Account for copies already committed in this job but not yet reflected in
	// the filesystem's reported free space, so two transfers cannot both pass
	// the same check and exhaust the volume between them.
	need += e.reserved()

	if int64(free) < need {
		return fmt.Errorf("%w: need %d bytes including margin, %d available",
			core.ErrDiskFull, need, free)
	}
	e.reserve(size)
	return nil
}

// cleanupFailed removes a partial staging file after a failure.
//
// The target itself is deliberately untouched: if promotion had already moved
// it aside, recovery restores it rather than this path guessing.
func (e *Engine) cleanupFailed(ctx context.Context, dst core.Store, stage string, entry *state.JournalEntry) {
	if entry.Status != state.JournalStarted && entry.Status != state.JournalStaged {
		return
	}
	if err := dst.Remove(ctx, stage); err != nil && !core.IsNotExist(err) {
		e.emit(events.Event{Type: events.ScanError, Phase: events.PhaseCleanup,
			Error: fmt.Sprintf("could not remove staging file %s: %v", stage, err)})
	}
}

func (e *Engine) baselineFor(matchKey, rel string, info core.DirEntry) *core.BaselineEntry {
	now := time.Now().UnixNano()
	// After a successful copy both sides hold identical content, so the
	// baseline records the same size and time for each.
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

var errNotResumable = errors.New("not resumable")
