package transfer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sean5446/smb-sync/internal/state"
)

// Resuming into a source that changed produces a file that is half old and
// half new, at exactly the right size to pass every check. That is silent
// corruption dressed as success, so the only safe response is to start over.
func TestResumeRefusesWhenSourceChanged(t *testing.T) {
	f := newFixture(t)
	const full = "0123456789abcdefghij"
	f.write(f.srcDir, "a.txt", full)

	srcInfo, err := f.src.Stat(ctxT(t), "a.txt")
	if err != nil {
		t.Fatal(err)
	}

	stage := stageName("a.txt", "job1", 0)
	f.write(f.dstDir, stage, "01234") // a partial copy from an interrupted run

	// A journal row describing the interrupted copy, but recording a DIFFERENT
	// source size: the source changed since.
	e := &state.JournalEntry{
		MappingID: 1, JobID: "old", MatchKey: "a.txt", DisplayPath: "a.txt",
		Action: "copy_to_remote", Source: "local", StagePath: stage,
		SourceSize: 999, SourceMTimeNS: srcInfo.MTimeNS, BytesTotal: 999,
	}
	if err := f.db.BeginJournal(ctxT(t), e); err != nil {
		t.Fatal(err)
	}

	eng := f.engine(f.dst)
	eng.jobID = "job1"
	eng.rate = newRate()
	if off := eng.resumeOffset(ctxT(t), f.dst, stage, srcInfo, 0); off != 0 {
		t.Errorf("offset = %d; a changed source must force a restart from 0", off)
	}

	// End to end: the resulting file must be the complete new content.
	if _, err := eng.Apply(ctxT(t), plan("job1", copyAction("a.txt", int64(len(full))))); err != nil {
		t.Fatal(err)
	}
	if got := f.read(f.dstDir, "a.txt"); got != full {
		t.Errorf("content = %q, want the complete source", got)
	}
}

// With the source demonstrably unchanged, a partial staging file is continued
// rather than re-sent, which is the whole point of resume on a large file.
func TestResumeContinuesWhenSourceUnchanged(t *testing.T) {
	f := newFixture(t)
	const full = "0123456789abcdefghij"
	f.write(f.srcDir, "a.txt", full)

	srcInfo, err := f.src.Stat(ctxT(t), "a.txt")
	if err != nil {
		t.Fatal(err)
	}

	stage := stageName("a.txt", "job1", 0)
	f.write(f.dstDir, stage, full[:5])

	e := &state.JournalEntry{
		MappingID: 1, JobID: "old", MatchKey: "a.txt", DisplayPath: "a.txt",
		Action: "copy_to_remote", Source: "local", StagePath: stage,
		SourceSize: srcInfo.Size, SourceMTimeNS: srcInfo.MTimeNS, BytesTotal: srcInfo.Size,
	}
	if err := f.db.BeginJournal(ctxT(t), e); err != nil {
		t.Fatal(err)
	}

	eng := f.engine(f.dst)
	eng.jobID = "job1"
	eng.rate = newRate()
	if off := eng.resumeOffset(ctxT(t), f.dst, stage, srcInfo, 0); off != 5 {
		t.Errorf("offset = %d, want 5", off)
	}

	if _, err := eng.Apply(ctxT(t), plan("job1", copyAction("a.txt", srcInfo.Size))); err != nil {
		t.Fatal(err)
	}
	if got := f.read(f.dstDir, "a.txt"); got != full {
		t.Errorf("a resumed copy must reconstruct the whole file, got %q", got)
	}
}

// An orphaned staging file with no journal row proves nothing about its
// contents, so it must not be continued.
func TestResumeRefusesWithoutJournalEvidence(t *testing.T) {
	f := newFixture(t)
	f.write(f.srcDir, "a.txt", "0123456789")
	srcInfo, _ := f.src.Stat(ctxT(t), "a.txt")

	stage := stageName("a.txt", "job1", 0)
	f.write(f.dstDir, stage, "XXXXX") // five bytes of something unknown

	eng := f.engine(f.dst)
	eng.jobID = "job1"
	eng.rate = newRate()
	if off := eng.resumeOffset(ctxT(t), f.dst, stage, srcInfo, 0); off != 0 {
		t.Errorf("offset = %d; with no journal evidence the copy must restart", off)
	}

	if _, err := eng.Apply(ctxT(t), plan("job1", copyAction("a.txt", srcInfo.Size))); err != nil {
		t.Fatal(err)
	}
	if got := f.read(f.dstDir, "a.txt"); got != "0123456789" {
		t.Errorf("content = %q; the unknown bytes must not have survived", got)
	}
}

// The no-replace rename contract, exercised through the real platform
// primitive. Go's os.Rename replaces silently, which would destroy the backup
// the staging sequence depends on.
func TestRenameRefusesToReplace(t *testing.T) {
	f := newFixture(t)
	f.write(f.dstDir, "from.txt", "source")
	f.write(f.dstDir, "to.txt", "MUST SURVIVE")

	err := f.dst.Rename(ctxT(t), "from.txt", "to.txt")
	if err == nil {
		t.Fatal("rename onto an existing file must fail")
	}
	if got := f.read(f.dstDir, "to.txt"); got != "MUST SURVIVE" {
		t.Errorf("the destination was overwritten: %q", got)
	}
	if !f.exists(f.dstDir, "from.txt") {
		t.Error("the source should be left alone after a refused rename")
	}

	// Renaming onto a free name still works.
	if err := f.dst.Rename(ctxT(t), "from.txt", "new.txt"); err != nil {
		t.Fatalf("rename to a free name should succeed: %v", err)
	}
	if got := f.read(f.dstDir, "new.txt"); got != "source" {
		t.Errorf("content = %q", got)
	}
}

// Paths that try to escape the mapping root are refused at the last moment
// before a real filesystem call, even if they somehow got this far.
func TestStoreRefusesEscapingPaths(t *testing.T) {
	f := newFixture(t)
	outside := filepath.Join(filepath.Dir(f.dstDir), "outside.txt")
	if err := os.WriteFile(outside, []byte("not yours"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"../outside.txt", "a/../../outside.txt"} {
		if _, err := f.dst.Create(ctxT(t), bad, false); err == nil {
			t.Errorf("Create(%q) should be refused", bad)
		}
		if err := f.dst.Remove(ctxT(t), bad); err == nil {
			t.Errorf("Remove(%q) should be refused", bad)
		}
	}
	if got, _ := os.ReadFile(outside); string(got) != "not yours" {
		t.Error("a file outside the mapping was modified")
	}
}

func TestRateReportsNothingUntilMeaningful(t *testing.T) {
	r := newRate()
	if r.current() != 0 {
		t.Error("a rate with no samples should report 0, not a wild guess")
	}
	r.add(1000)
	if r.current() != 0 {
		t.Error("one sample is not enough to compute a rate")
	}
	time.Sleep(10 * time.Millisecond)
	r.add(1000)
	if r.current() <= 0 {
		t.Error("two samples should produce a rate")
	}
	if r.done() != 2000 {
		t.Errorf("total = %d, want 2000", r.done())
	}
}

func TestSafetyMarginFollowsTheRule(t *testing.T) {
	// max(64 MiB, min(1% of file, 1 GiB))
	cases := []struct{ size, want int64 }{
		{100, 64 << 20},            // tiny file: the 64 MiB floor
		{10 << 30, 10 << 30 / 100}, // 10 GiB: 1% is above the floor
		{1000 << 30, 1 << 30},      // huge file: capped at 1 GiB
	}
	for _, c := range cases {
		if got := safetyMargin(c.size); got != c.want {
			t.Errorf("safetyMargin(%d) = %d, want %d", c.size, got, c.want)
		}
	}
}

func TestIsAppOwnedMatchesOnlyOurFiles(t *testing.T) {
	ours := []string{
		stageName("a.mkv", "job1", 0),
		backupName("a.mkv", "job1", 0),
	}
	for _, n := range ours {
		if !IsAppOwned(n) {
			t.Errorf("%q should be recognised as app-owned", n)
		}
	}
	// A user's own backup must not be mistaken for ours and hidden.
	theirs := []string{"notes.bak", "archive.cp", "video.mkv.bak", "data.backup"}
	for _, n := range theirs {
		if IsAppOwned(n) {
			t.Errorf("%q is a user file and must not be treated as app-owned", n)
		}
	}
	if !strings.Contains(stageName("a.mkv", "j", 0), "a.mkv") {
		t.Error("staging names should keep the original name visible for debugging")
	}
}
