package diff

import (
	"testing"

	"github.com/sean5446/smb-sync/internal/core"
)

func fileRow(path string, status core.Status, size, mtime int64, fileID uint64) core.Diff {
	e := &core.Entry{MatchKey: path, DisplayPath: path, Kind: core.KindFile,
		Size: size, MTimeNS: mtime, FileID: fileID}
	row := core.Diff{MatchKey: path, Path: path, Status: status}
	// A new_local or deleted_local row is one where the local side is the one
	// that still has (or had) the file.
	row.Local = e
	return row
}

const mib = 1 << 20

func TestRenameDetectionPairsAMovedFile(t *testing.T) {
	res := &Result{HasBaseline: true, Rows: []core.Diff{
		fileRow("Movies/New/film.mkv", core.StatusNewLocal, 5*mib, 1000, 42),
		fileRow("Movies/Old/film.mkv", core.StatusDeletedLocal, 5*mib, 1000, 42),
	}}

	if n := DetectRenames(res, DefaultRenameOptions()); n != 1 {
		t.Fatalf("want 1 rename, got %d", n)
	}

	var add, del *core.Diff
	for i := range res.Rows {
		if res.Rows[i].Path == "Movies/New/film.mkv" {
			add = &res.Rows[i]
		} else {
			del = &res.Rows[i]
		}
	}
	if add.Status != core.StatusRenamed || add.RenameFrom != "Movies/Old/film.mkv" {
		t.Errorf("addition should become the rename: %+v", add)
	}
	if del.Action != core.ActionNone || del.AbsorbedBy != add.MatchKey {
		t.Errorf("deletion should be absorbed, not acted on: %+v", del)
	}
	// It must still require confirmation.
	if add.Note == "" {
		t.Error("a detected move must be flagged for confirmation")
	}
}

// Exact timestamps only. The 1-2 second tolerance used for change detection
// would pair files that merely look similar.
func TestRenameDetectionRequiresExactTimestamps(t *testing.T) {
	res := &Result{Rows: []core.Diff{
		fileRow("new.mkv", core.StatusNewLocal, 5*mib, 1000, 0),
		fileRow("old.mkv", core.StatusDeletedLocal, 5*mib, 1001, 0),
	}}
	if n := DetectRenames(res, DefaultRenameOptions()); n != 0 {
		t.Errorf("a one-nanosecond difference must not pair, got %d renames", n)
	}
}

// Small files are cheap to re-copy and are where false pairs cluster.
func TestRenameDetectionIgnoresSmallFiles(t *testing.T) {
	res := &Result{Rows: []core.Diff{
		fileRow("new.txt", core.StatusNewLocal, 100, 1000, 0),
		fileRow("old.txt", core.StatusDeletedLocal, 100, 1000, 0),
	}}
	if n := DetectRenames(res, DefaultRenameOptions()); n != 0 {
		t.Errorf("files below the size floor must not pair, got %d", n)
	}
}

// Two equally plausible partners means pairing none: moving the wrong file is
// worse than re-copying.
func TestRenameDetectionRefusesAmbiguousPairs(t *testing.T) {
	res := &Result{Rows: []core.Diff{
		fileRow("newA.mkv", core.StatusNewLocal, 5*mib, 1000, 0),
		fileRow("newB.mkv", core.StatusNewLocal, 5*mib, 1000, 0),
		fileRow("old.mkv", core.StatusDeletedLocal, 5*mib, 1000, 0),
	}}
	if n := DetectRenames(res, DefaultRenameOptions()); n != 0 {
		t.Errorf("an ambiguous pairing must be refused, got %d renames", n)
	}
	for _, r := range res.Rows {
		if r.Status == core.StatusRenamed {
			t.Errorf("%s should have been left alone", r.Path)
		}
	}
}

// File identity vetoes a pair that size and time would have accepted.
func TestRenameDetectionVetoedByFileIdentity(t *testing.T) {
	res := &Result{Rows: []core.Diff{
		fileRow("new.mkv", core.StatusNewLocal, 5*mib, 1000, 111),
		fileRow("old.mkv", core.StatusDeletedLocal, 5*mib, 1000, 222),
	}}
	if n := DetectRenames(res, DefaultRenameOptions()); n != 0 {
		t.Errorf("differing file ids must veto the pair, got %d renames", n)
	}
}

// A deletion on one side and an addition on the other is not a move; it is a
// file that needs copying across.
func TestRenameDetectionDoesNotPairAcrossSides(t *testing.T) {
	add := fileRow("new.mkv", core.StatusNewRemote, 5*mib, 1000, 0)
	add.Local, add.Remote = nil, add.Local
	res := &Result{Rows: []core.Diff{
		add,
		fileRow("old.mkv", core.StatusDeletedLocal, 5*mib, 1000, 0),
	}}
	if n := DetectRenames(res, DefaultRenameOptions()); n != 0 {
		t.Errorf("a cross-side pair is not a move, got %d renames", n)
	}
}

func TestRenameDetectionCanBeDisabled(t *testing.T) {
	res := &Result{Rows: []core.Diff{
		fileRow("new.mkv", core.StatusNewLocal, 5*mib, 1000, 42),
		fileRow("old.mkv", core.StatusDeletedLocal, 5*mib, 1000, 42),
	}}
	if n := DetectRenames(res, RenameOptions{Enabled: false}); n != 0 {
		t.Errorf("detection disabled should pair nothing, got %d", n)
	}
}
