package diff

import (
	"testing"

	"github.com/sean5446/smb-sync/internal/core"
)

func row(path string, kind core.Kind, action core.Action, status core.Status) core.Diff {
	return core.Diff{MatchKey: path, Path: path, Status: status, Action: action,
		Local: &core.Entry{DisplayPath: path, Kind: kind, Size: 10}}
}

// Order is a correctness property, not tidiness: a file cannot be copied into a
// directory that does not exist yet, and a directory cannot be removed before
// its contents.
func TestPlanOrdering(t *testing.T) {
	res := &Result{HasBaseline: true, Rows: []core.Diff{
		row("a/b/c/deep.mkv", core.KindFile, core.ActionCopyToRemote, core.StatusNewLocal),
		row("a/b/c", core.KindDir, core.ActionCopyToRemote, core.StatusNewLocal),
		row("a", core.KindDir, core.ActionCopyToRemote, core.StatusNewLocal),
		row("a/b", core.KindDir, core.ActionCopyToRemote, core.StatusNewLocal),
		row("old/x/y", core.KindDir, core.ActionDeleteRemote, core.StatusDeletedLocal),
		row("old/x", core.KindDir, core.ActionDeleteRemote, core.StatusDeletedLocal),
		row("old/x/y/file.mkv", core.KindFile, core.ActionDeleteRemote, core.StatusDeletedLocal),
	}}

	p := BuildPlan(1, "", res)

	pos := map[string]int{}
	for _, a := range p.Actions {
		pos[a.DisplayPath] = a.Seq
	}

	// Directories are created parents first.
	if !(pos["a"] < pos["a/b"] && pos["a/b"] < pos["a/b/c"]) {
		t.Errorf("parent directories must be created before children: %v", pos)
	}
	// The file lands after the directory that holds it.
	if !(pos["a/b/c"] < pos["a/b/c/deep.mkv"]) {
		t.Errorf("a file must be copied after its directory exists: %v", pos)
	}
	// Contents are removed before the directory holding them.
	if !(pos["old/x/y/file.mkv"] < pos["old/x/y"]) {
		t.Errorf("files must be deleted before their directory: %v", pos)
	}
	// Directories are removed children first.
	if !(pos["old/x/y"] < pos["old/x"]) {
		t.Errorf("child directories must be removed before parents: %v", pos)
	}
	// All creation happens before any deletion.
	if !(pos["a/b/c/deep.mkv"] < pos["old/x/y/file.mkv"]) {
		t.Errorf("copies should precede deletions: %v", pos)
	}
}

// A plan must show what it refused to decide. Dropping conflicts would make it
// look complete while quietly leaving differences behind.
func TestPlanKeepsBlockedRowsVisible(t *testing.T) {
	res := &Result{HasBaseline: true, Rows: []core.Diff{
		row("ok.mkv", core.KindFile, core.ActionCopyToRemote, core.StatusNewLocal),
		row("fight.mkv", core.KindFile, core.ActionConflict, core.StatusConflictModified),
	}}

	p := BuildPlan(1, "", res)

	if p.Summary.Blocked != 1 {
		t.Errorf("blocked count = %d, want 1", p.Summary.Blocked)
	}
	if p.Summary.Operations() != 1 {
		t.Errorf("a conflict must not count as an operation, got %d", p.Summary.Operations())
	}

	var blocked *core.PlanAction
	for i := range p.Actions {
		if p.Actions[i].DisplayPath == "fight.mkv" {
			blocked = &p.Actions[i]
		}
	}
	if blocked == nil {
		t.Fatal("the conflicting path must still appear in the plan")
	}
	if blocked.Status != core.ActionBlocked {
		t.Errorf("status = %q, want blocked", blocked.Status)
	}
	if blocked.Reason == "" {
		t.Error("a blocked action must say why")
	}
	// Blocked rows sort last so the executable part reads as a contiguous list.
	if blocked.Seq != len(p.Actions)-1 {
		t.Errorf("blocked rows should sort last, got seq %d of %d", blocked.Seq, len(p.Actions))
	}
}

func TestPlanBytesCountOnlyCopies(t *testing.T) {
	res := &Result{HasBaseline: true, Rows: []core.Diff{
		{MatchKey: "a", Path: "a", Status: core.StatusNewLocal, Action: core.ActionCopyToRemote,
			Local: &core.Entry{DisplayPath: "a", Kind: core.KindFile, Size: 1000}},
		{MatchKey: "b", Path: "b", Status: core.StatusNewRemote, Action: core.ActionCopyToLocal,
			Remote: &core.Entry{DisplayPath: "b", Kind: core.KindFile, Size: 500}},
		{MatchKey: "c", Path: "c", Status: core.StatusDeletedLocal, Action: core.ActionDeleteRemote,
			Remote: &core.Entry{DisplayPath: "c", Kind: core.KindFile, Size: 9999}},
	}}

	p := BuildPlan(1, "", res)
	if p.Summary.BytesToCopy != 1500 {
		t.Errorf("bytes should count copies only, got %d want 1500", p.Summary.BytesToCopy)
	}
	if p.Summary.DeleteRemote != 1 {
		t.Errorf("delete not counted: %+v", p.Summary)
	}
}
