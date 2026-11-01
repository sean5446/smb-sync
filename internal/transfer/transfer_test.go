package transfer

import (
	"strings"
	"testing"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/state"
)

func TestCopyCreatesFileAndLeavesNoDebris(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "Movies/a.mkv", "hello world")

	e := f.engine(f.dst)
	rep, err := e.Apply(ctxT(t), plan("job1", copyAction("Movies/a.mkv", 11)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Copied != 1 || rep.Failed != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if got := f.read(f.dstDir, "Movies/a.mkv"); got != "hello world" {
		t.Errorf("content = %q", got)
	}
	// No staging or backup files left behind.
	for _, name := range f.siblings(f.dstDir, "Movies") {
		if IsAppOwned(name) {
			t.Errorf("left app debris behind: %s", name)
		}
	}
}

// The central safety property: an existing file is preserved until a complete
// replacement is in place, and the old content ends up recoverable in the
// trash rather than destroyed.
func TestOverwritePreservesTheOriginalInTrash(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "a.txt", "NEW CONTENT")
	f.write(f.dstDir, "a.txt", "old content worth keeping")

	e := f.engine(f.dst)
	if _, err := e.Apply(ctxT(t), plan("job1", copyAction("a.txt", 11))); err != nil {
		t.Fatal(err)
	}

	if got := f.read(f.dstDir, "a.txt"); got != "NEW CONTENT" {
		t.Errorf("target not replaced: %q", got)
	}
	// The previous content must still exist somewhere under the trash.
	found := ""
	for _, name := range f.siblings(f.dstDir, TrashDir+"/job1") {
		if strings.HasPrefix(name, "a.txt") {
			found = f.read(f.dstDir, TrashDir+"/job1/"+name)
		}
	}
	if found != "old content worth keeping" {
		t.Errorf("the replaced content must be recoverable from the trash, found %q", found)
	}
}

// If promotion fails after the target was moved aside, the original must come
// back. Leaving the target missing is the one unacceptable outcome.
func TestFailedPromotionRestoresTheOriginal(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "a.txt", "new")
	f.write(f.dstDir, "a.txt", "ORIGINAL")

	// Fail the rename that moves the staged file onto the target name, after
	// the backup rename has already happened.
	faulty := &faultStore{Store: f.dst, failRenameFrom: stageInfix}
	e := f.engine(faulty)

	rep, err := e.Apply(ctxT(t), plan("job1", copyAction("a.txt", 3)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 1 {
		t.Fatalf("expected the action to fail, got %+v", rep)
	}
	if !f.exists(f.dstDir, "a.txt") {
		t.Fatal("the original file is missing after a failed promotion")
	}
	if got := f.read(f.dstDir, "a.txt"); got != "ORIGINAL" {
		t.Errorf("original content not restored: %q", got)
	}
}

// A truncated copy must be caught while the original is still intact, so the
// user never ends up with a short file in place of a good one.
func TestTruncatedCopyIsRejectedBeforeReplacing(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "a.txt", "the full content")
	f.write(f.dstDir, "a.txt", "ORIGINAL")

	faulty := &faultStore{Store: f.dst, shortWrite: true}
	e := f.engine(faulty)

	rep, err := e.Apply(ctxT(t), plan("job1", copyAction("a.txt", 16)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 1 {
		t.Fatalf("a short write must fail the action, got %+v", rep)
	}
	if got := f.read(f.dstDir, "a.txt"); got != "ORIGINAL" {
		t.Errorf("the original must be untouched, got %q", got)
	}
	if !strings.Contains(rep.Failures[0].Error, "bytes") {
		t.Errorf("the error should name the size mismatch, got %q", rep.Failures[0].Error)
	}
}

// Free space is checked before the destination is touched, and an unknown
// answer is a refusal rather than an assumption.
func TestInsufficientSpaceRefusesBeforeTouchingTarget(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "big.bin", strings.Repeat("x", 4096))
	f.write(f.dstDir, "big.bin", "ORIGINAL")

	faulty := &faultStore{Store: f.dst, useFreeBytes: true, freeBytes: 1024}
	e := f.engine(faulty)

	rep, err := e.Apply(ctxT(t), plan("job1", copyAction("big.bin", 4096)))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Failed != 1 {
		t.Fatalf("expected a refusal, got %+v", rep)
	}
	if !strings.Contains(rep.Failures[0].Error, "full") {
		t.Errorf("error should mention the destination being full, got %q", rep.Failures[0].Error)
	}
	if got := f.read(f.dstDir, "big.bin"); got != "ORIGINAL" {
		t.Errorf("the target must be untouched, got %q", got)
	}
	for _, name := range f.siblings(f.dstDir, "") {
		if IsAppOwned(name) {
			t.Errorf("a refused copy must leave no staging file, found %s", name)
		}
	}
}

func TestUnknownFreeSpaceIsRefusal(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "a.txt", "content")

	faulty := &faultStore{Store: f.dst, failStatfs: true}
	e := f.engine(faulty)

	rep, _ := e.Apply(ctxT(t), plan("job1", copyAction("a.txt", 7)))
	if rep.Failed != 1 {
		t.Fatalf("unknown free space must refuse, not proceed: %+v", rep)
	}
	if f.exists(f.dstDir, "a.txt") {
		t.Error("nothing should have been written")
	}
}

// Deletes move files to the trash; nothing is ever unlinked.
func TestDeleteMovesToTrash(t *testing.T) {
	f := newFixture(t)
	f.write(f.dstDir, "gone.txt", "do not lose me")

	e := f.engine(f.dst)
	p := plan("job1", core.PlanAction{
		MatchKey: "gone.txt", DisplayPath: "gone.txt", Action: core.ActionDeleteRemote,
		Kind: core.KindFile, Status: core.ActionPending,
	})
	rep, err := e.Apply(ctxT(t), p)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Deleted != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if f.exists(f.dstDir, "gone.txt") {
		t.Error("file should have been moved out of the way")
	}
	if got := f.read(f.dstDir, TrashDir+"/job1/gone.txt"); got != "do not lose me" {
		t.Errorf("file must be recoverable from the trash, got %q", got)
	}
}

// A non-empty directory is never removed, even when the plan says to:
// something is in there that the plan did not account for.
func TestNonEmptyDirectoryIsNotRemoved(t *testing.T) {
	f := newFixture(t)
	f.write(f.dstDir, "dir/unexpected.txt", "someone else put this here")

	e := f.engine(f.dst)
	p := plan("job1", core.PlanAction{
		MatchKey: "dir", DisplayPath: "dir", Action: core.ActionDeleteRemote,
		Kind: core.KindDir, Status: core.ActionPending,
	})
	rep, _ := e.Apply(ctxT(t), p)

	if rep.Failed != 1 {
		t.Fatalf("expected a refusal, got %+v", rep)
	}
	if !f.exists(f.dstDir, "dir/unexpected.txt") {
		t.Fatal("the unexpected file was destroyed")
	}
	if !strings.Contains(rep.Failures[0].Error, "not empty") {
		t.Errorf("error should say the directory is not empty, got %q", rep.Failures[0].Error)
	}
}

// Dry run reports the work without performing any of it.
func TestDryRunTouchesNothing(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "a.txt", "content")
	f.write(f.dstDir, "b.txt", "existing")

	e := f.engine(f.dst)
	e.DryRun = true

	rep, err := e.Apply(ctxT(t), plan("job1",
		copyAction("a.txt", 7),
		core.PlanAction{MatchKey: "b.txt", DisplayPath: "b.txt",
			Action: core.ActionDeleteRemote, Kind: core.KindFile, Status: core.ActionPending},
	))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Copied != 1 || rep.Deleted != 1 {
		t.Errorf("dry run should still report the work: %+v", rep)
	}
	if f.exists(f.dstDir, "a.txt") {
		t.Error("dry run copied a file")
	}
	if !f.exists(f.dstDir, "b.txt") {
		t.Error("dry run deleted a file")
	}
}

// A successful copy records the baseline, so the next comparison sees the two
// sides as in sync rather than as a fresh difference.
func TestSuccessfulCopyUpdatesBaseline(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "a.txt", "content")

	e := f.engine(f.dst)
	if _, err := e.Apply(ctxT(t), plan("job1", copyAction("a.txt", 7))); err != nil {
		t.Fatal(err)
	}

	bl, err := f.db.LoadBaseline(ctxT(t), 1, "")
	if err != nil {
		t.Fatal(err)
	}
	b, ok := bl["a.txt"]
	if !ok {
		t.Fatal("no baseline row written after a successful copy")
	}
	if b.LocalSize != 7 || b.RemoteSize != 7 {
		t.Errorf("baseline should record both sides as 7 bytes: %+v", b)
	}
}

// A failed copy must NOT record a baseline, or the next run would believe the
// two sides had been in sync and treat the untouched destination as a deletion.
func TestFailedCopyDoesNotUpdateBaseline(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "a.txt", "content")

	faulty := &faultStore{Store: f.dst, failCreate: true}
	e := f.engine(faulty)
	rep, _ := e.Apply(ctxT(t), plan("job1", copyAction("a.txt", 7)))
	if rep.Failed != 1 {
		t.Fatalf("expected failure, got %+v", rep)
	}

	bl, err := f.db.LoadBaseline(ctxT(t), 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(bl) != 0 {
		t.Errorf("a failed copy must leave no baseline row, got %+v", bl)
	}
}

func TestJournalRecordsSourceStateForResume(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "a.txt", "content")

	e := f.engine(f.dst)
	if _, err := e.Apply(ctxT(t), plan("job1", copyAction("a.txt", 7))); err != nil {
		t.Fatal(err)
	}

	rows, err := f.db.ListJournal(ctxT(t), 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 journal row, got %d", len(rows))
	}
	if rows[0].Status != state.JournalCommitted {
		t.Errorf("status = %q, want committed", rows[0].Status)
	}
	// Without these a resume cannot prove the source is unchanged.
	if rows[0].SourceSize != 7 || rows[0].SourceMTimeNS == 0 {
		t.Errorf("journal must record the source size and mtime: %+v", rows[0])
	}
}
