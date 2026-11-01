package diff

import (
	"testing"

	"github.com/sean5446/smb-sync/internal/core"
)

func planWith(actions ...core.PlanAction) *core.Plan {
	p := &core.Plan{MappingID: 1, Actions: actions}
	for i := range p.Actions {
		if p.Actions[i].Status == "" {
			p.Actions[i].Status = core.ActionPending
		}
	}
	p.Summary = summarize(p.Actions)
	return p
}

func copyAct(key, path string, kind core.Kind, size int64) core.PlanAction {
	return core.PlanAction{
		MatchKey: key, DisplayPath: path, Action: core.ActionCopyToRemote,
		Kind: kind, Status: core.ActionPending, BytesTotal: size,
	}
}

func keys(p *core.Plan) []string {
	var out []string
	for _, a := range p.Actions {
		if a.Status == core.ActionPending {
			out = append(out, a.MatchKey)
		}
	}
	return out
}

func TestSelectKeepsOnlyWhatWasPicked(t *testing.T) {
	p := planWith(
		copyAct("a.mkv", "a.mkv", core.KindFile, 10),
		copyAct("b.mkv", "b.mkv", core.KindFile, 20),
		copyAct("c.mkv", "c.mkv", core.KindFile, 40),
	)
	got, rep := SelectPlan(p, []core.SelectedAction{{MatchKey: "b.mkv"}})

	if g := keys(got); len(g) != 1 || g[0] != "b.mkv" {
		t.Fatalf("kept %v, want just b.mkv", g)
	}
	if got.Summary.BytesToCopy != 20 {
		t.Errorf("bytes %d, want 20: the summary must describe the narrowed plan, not the original",
			got.Summary.BytesToCopy)
	}
	if !rep.Clean() {
		t.Errorf("report should be clean, got %+v", rep)
	}
}

// Selecting a file but not the folder it lands in is not a choice, it is a way
// to make the copy fail.
func TestSelectPullsInTheDirectoriesACopyNeeds(t *testing.T) {
	p := planWith(
		copyAct("movies", "Movies", core.KindDir, 0),
		copyAct("movies/2024", "Movies/2024", core.KindDir, 0),
		copyAct("movies/2024/a.mkv", "Movies/2024/a.mkv", core.KindFile, 10),
		copyAct("other", "Other", core.KindDir, 0),
	)
	got, rep := SelectPlan(p, []core.SelectedAction{{MatchKey: "movies/2024/a.mkv"}})

	want := map[string]bool{"movies": true, "movies/2024": true, "movies/2024/a.mkv": true}
	for _, k := range keys(got) {
		if !want[k] {
			t.Errorf("kept %q, which was neither picked nor needed", k)
		}
		delete(want, k)
	}
	if len(want) > 0 {
		t.Errorf("missing %v: a selected file needs its parent folders created", want)
	}
	if len(rep.Implied) != 2 {
		t.Errorf("report names %d implied folders, want 2", len(rep.Implied))
	}

	// The directories must still come before the file they contain.
	var sawFile bool
	for _, a := range got.Actions {
		if a.Kind == core.KindFile {
			sawFile = true
		} else if sawFile {
			t.Error("a folder is created after the file that goes in it")
		}
	}
}

// This is the property that makes a selection safe to carry across a re-plan.
func TestSelectRefusesAPathWhoseActionChanged(t *testing.T) {
	p := planWith(core.PlanAction{
		MatchKey: "a.mkv", DisplayPath: "a.mkv", Action: core.ActionDeleteRemote,
		Kind: core.KindFile, Status: core.ActionPending,
	})
	got, rep := SelectPlan(p, []core.SelectedAction{
		{MatchKey: "a.mkv", Action: core.ActionCopyToRemote},
	})

	if len(keys(got)) != 0 {
		t.Fatal("applied an action the user never agreed to")
	}
	if len(rep.Mismatched) != 1 {
		t.Fatalf("got %d mismatches, want 1", len(rep.Mismatched))
	}
	m := rep.Mismatched[0]
	if m.Wanted != core.ActionCopyToRemote || m.Now != core.ActionDeleteRemote {
		t.Errorf("mismatch reports %s -> %s, want copy -> delete", m.Wanted, m.Now)
	}
	if rep.Clean() {
		t.Error("a mismatch must not report as clean")
	}
}

func TestSelectReportsPathsThatNoLongerNeedAnything(t *testing.T) {
	p := planWith(copyAct("a.mkv", "a.mkv", core.KindFile, 10))
	got, rep := SelectPlan(p, []core.SelectedAction{
		{MatchKey: "a.mkv"}, {MatchKey: "gone.mkv"},
	})
	if len(keys(got)) != 1 {
		t.Fatalf("kept %v, want just a.mkv", keys(got))
	}
	if len(rep.Missing) != 1 || rep.Missing[0] != "gone.mkv" {
		t.Errorf("missing %v, want [gone.mkv]", rep.Missing)
	}
}

// Blocked rows are reporting-only. Dropping them would make a narrowed plan
// look like it had decided things it had refused to decide.
func TestSelectKeepsBlockedRows(t *testing.T) {
	p := planWith(
		copyAct("a.mkv", "a.mkv", core.KindFile, 10),
		core.PlanAction{
			MatchKey: "c.mkv", DisplayPath: "c.mkv", Action: core.ActionConflict,
			Kind: core.KindFile, Status: core.ActionBlocked, Reason: "conflict_modified",
		},
	)
	got, _ := SelectPlan(p, []core.SelectedAction{{MatchKey: "a.mkv"}})
	if got.Summary.Blocked != 1 {
		t.Errorf("blocked count is %d, want 1", got.Summary.Blocked)
	}
}

func TestSelectingNothingProducesAnEmptyPlanNotAFullOne(t *testing.T) {
	p := planWith(copyAct("a.mkv", "a.mkv", core.KindFile, 10))
	got, _ := SelectPlan(p, []core.SelectedAction{{MatchKey: "nope"}})
	if got.Summary.Operations() != 0 {
		t.Fatalf("a selection that matched nothing produced %d operations; "+
			"falling back to the whole plan would apply what was never chosen",
			got.Summary.Operations())
	}
}
