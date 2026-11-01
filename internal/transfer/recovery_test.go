package transfer

import (
	"strings"
	"testing"

	"github.com/sean5446/smb-sync/internal/state"
)

// These tests reconstruct the exact on-disk and journal state a crash would
// leave at each step of the staging sequence, then run recovery against it.
// That is the only way to cover these paths: the states exist for microseconds
// in a real run and cannot be hit reliably by killing a process.

func (f *fixture) journalRow(status, rel, stage, backup string, srcSize int64) int64 {
	f.t.Helper()
	e := &state.JournalEntry{
		MappingID: 1, JobID: "job1", MatchKey: rel, DisplayPath: rel,
		Action: "copy_to_remote", Source: "local", Destination: rel,
		StagePath: stage, BackupPath: backup,
		SourceSize: srcSize, SourceMTimeNS: 12345, BytesTotal: srcSize,
	}
	if err := f.db.BeginJournal(ctxT(f.t), e); err != nil {
		f.t.Fatal(err)
	}
	if status != state.JournalStarted {
		if err := f.db.AdvanceJournal(ctxT(f.t), e.ID, status, srcSize); err != nil {
			f.t.Fatal(err)
		}
	}
	return e.ID
}

func (f *fixture) recovery() *Recovery {
	return &Recovery{MappingID: 1, Local: f.src, Remote: f.dst, DB: f.db}
}

// Crash after writing the staging file but before touching the target: the
// destination was never modified, so the staging file is just debris.
func TestRecoveryDiscardsStagingWhenTargetUntouched(t *testing.T) {
	f := newFixture(t)
	stage := stageName("a.txt", "job1", 0)
	f.write(f.dstDir, "a.txt", "ORIGINAL")
	f.write(f.dstDir, stage, "new content")
	f.journalRow(state.JournalStaged, "a.txt", stage, backupName("a.txt", "job1", 0), 11)

	rep, err := f.recovery().Run(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Quarantined) != 0 {
		t.Fatalf("unexpected quarantine: %+v", rep.Quarantined)
	}
	if got := f.read(f.dstDir, "a.txt"); got != "ORIGINAL" {
		t.Errorf("target must be untouched, got %q", got)
	}
	if f.exists(f.dstDir, stage) {
		t.Error("the stale staging file should have been removed")
	}
}

// Crash in the dangerous window: the target was renamed aside and the staged
// file had not yet taken its place, so nothing is at the target name. With a
// complete staged copy, recovery finishes what the interrupted run intended.
func TestRecoveryFinishesPromotionWhenStagedCopyIsComplete(t *testing.T) {
	f := newFixture(t)
	stage := stageName("a.txt", "job1", 0)
	backup := backupName("a.txt", "job1", 0)

	f.write(f.dstDir, stage, "new content") // 11 bytes, complete
	f.write(f.dstDir, backup, "ORIGINAL")   // target moved aside
	// note: nothing at "a.txt" right now, which is the state being recovered
	f.journalRow(state.JournalBackedUp, "a.txt", stage, backup, 11)

	rep, err := f.recovery().Run(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Quarantined) != 0 {
		t.Fatalf("unexpected quarantine: %+v", rep.Quarantined)
	}
	if got := f.read(f.dstDir, "a.txt"); got != "new content" {
		t.Errorf("promotion should have been completed, got %q", got)
	}
	// The displaced original stays recoverable.
	if !f.exists(f.dstDir, TrashDir+"/job1/a.txt.previous") {
		t.Error("the backup should have been moved to the trash")
	}
	// Baseline must now reflect the promoted content.
	bl, _ := f.db.LoadBaseline(ctxT(t), 1, "")
	if _, ok := bl["a.txt"]; !ok {
		t.Error("recovery should record the completed copy in the baseline")
	}
}

// Same window, but the staged copy is incomplete. Finishing the promotion
// would install a truncated file, so the original must come back instead.
func TestRecoveryRestoresOriginalWhenStagedCopyIsIncomplete(t *testing.T) {
	f := newFixture(t)
	stage := stageName("a.txt", "job1", 0)
	backup := backupName("a.txt", "job1", 0)

	f.write(f.dstDir, stage, "par") // 3 bytes of an expected 11
	f.write(f.dstDir, backup, "ORIGINAL")
	f.journalRow(state.JournalBackedUp, "a.txt", stage, backup, 11)

	rep, err := f.recovery().Run(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Quarantined) != 0 {
		t.Fatalf("unexpected quarantine: %+v", rep.Quarantined)
	}
	if got := f.read(f.dstDir, "a.txt"); got != "ORIGINAL" {
		t.Errorf("the original must be restored, got %q", got)
	}
	if f.exists(f.dstDir, stage) {
		t.Error("the incomplete staging file should have been removed")
	}
	bl, _ := f.db.LoadBaseline(ctxT(t), 1, "")
	if len(bl) != 0 {
		t.Error("a rolled-back copy must not be recorded in the baseline")
	}
}

// Crash after promotion but before the bookkeeping: the new content is already
// in place, so only the baseline and the backup cleanup are outstanding.
func TestRecoveryCompletesBookkeepingAfterPromotion(t *testing.T) {
	f := newFixture(t)
	backup := backupName("a.txt", "job1", 0)
	f.write(f.dstDir, "a.txt", "new content")
	f.write(f.dstDir, backup, "ORIGINAL")
	f.journalRow(state.JournalPromoted, "a.txt", stageName("a.txt", "job1", 0), backup, 11)

	rep, err := f.recovery().Run(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Quarantined) != 0 {
		t.Fatalf("unexpected quarantine: %+v", rep.Quarantined)
	}
	if got := f.read(f.dstDir, "a.txt"); got != "new content" {
		t.Errorf("content should be untouched, got %q", got)
	}
	bl, _ := f.db.LoadBaseline(ctxT(t), 1, "")
	if _, ok := bl["a.txt"]; !ok {
		t.Error("baseline should be recorded")
	}
	if f.exists(f.dstDir, backup) {
		t.Error("the backup should have been moved to the trash")
	}
}

// Recovery must be safe to run repeatedly: it decides from the filesystem, not
// from a step counter.
func TestRecoveryIsIdempotent(t *testing.T) {
	f := newFixture(t)
	stage := stageName("a.txt", "job1", 0)
	backup := backupName("a.txt", "job1", 0)
	f.write(f.dstDir, stage, "new content")
	f.write(f.dstDir, backup, "ORIGINAL")
	f.journalRow(state.JournalBackedUp, "a.txt", stage, backup, 11)

	first, err := f.recovery().Run(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Outcomes) != 1 {
		t.Fatalf("first run should have acted once, got %+v", first)
	}

	second, err := f.recovery().Run(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Empty() {
		t.Errorf("a second run should find nothing to do, got %+v", second)
	}
	if got := f.read(f.dstDir, "a.txt"); got != "new content" {
		t.Errorf("content changed on the second run: %q", got)
	}
}

// When recovery cannot establish a safe outcome it must quarantine the path
// and leave the row open, not guess.
func TestRecoveryQuarantinesWhatItCannotSettle(t *testing.T) {
	f := newFixture(t)
	stage := stageName("a.txt", "job1", 0)
	backup := backupName("a.txt", "job1", 0)
	// Neither a usable staged copy nor the backup exists, and the target is
	// absent. Nothing on disk can reconstruct the file.
	f.journalRow(state.JournalBackedUp, "a.txt", stage, backup, 11)

	rep, err := f.recovery().Run(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Quarantined) != 1 {
		t.Fatalf("expected one quarantined row, got %+v", rep)
	}
	if !strings.Contains(rep.Quarantined[0].Detail, "backup") {
		t.Errorf("the reason should explain what was missing, got %q", rep.Quarantined[0].Detail)
	}

	// The row stays open so it keeps surfacing until a human deals with it.
	open, err := f.db.OpenJournal(ctxT(t), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 {
		t.Error("a quarantined row must remain non-terminal")
	}
}
