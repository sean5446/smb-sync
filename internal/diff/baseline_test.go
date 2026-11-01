package diff

import (
	"testing"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/match"
	"github.com/sean5446/smb-sync/internal/scan"
)

const sec = int64(time.Second)

func base(n match.Normalizer, path string, lSize, lTime, rSize, rTime int64) core.BaselineEntry {
	return core.BaselineEntry{
		MatchKey:          n.Key(path),
		LocalDisplayPath:  path,
		LocalKind:         core.KindFile,
		LocalSize:         lSize,
		LocalMTimeNS:      lTime,
		RemoteDisplayPath: path,
		RemoteKind:        core.KindFile,
		RemoteSize:        rSize,
		RemoteMTimeNS:     rTime,
		SyncedAt:          1,
	}
}

func baselineMap(entries ...core.BaselineEntry) map[string]core.BaselineEntry {
	m := map[string]core.BaselineEntry{}
	for _, e := range entries {
		m[e.MatchKey] = e
	}
	return m
}

// The state table from PLAN.md, exercised end to end. These are the cases that
// decide whether data survives, so each one is named for the real situation it
// represents.
func TestClassifyAgainstBaseline(t *testing.T) {
	n := match.New(core.CaseFold)

	cases := []struct {
		name     string
		local    *core.Entry
		remote   *core.Entry
		baseline *core.BaselineEntry
		want     core.Status
		wantAct  core.Action
	}{
		{
			name:     "untouched since last sync",
			local:    ptr(entry(n, "f", 100, 1000*sec, core.KindFile)),
			remote:   ptr(entry(n, "f", 100, 1000*sec, core.KindFile)),
			baseline: bptr(base(n, "f", 100, 1000*sec, 100, 1000*sec)),
			want:     core.StatusSame,
			wantAct:  core.ActionNone,
		},
		{
			name:     "edited locally",
			local:    ptr(entry(n, "f", 200, 2000*sec, core.KindFile)),
			remote:   ptr(entry(n, "f", 100, 1000*sec, core.KindFile)),
			baseline: bptr(base(n, "f", 100, 1000*sec, 100, 1000*sec)),
			want:     core.StatusModifiedLocal,
			wantAct:  core.ActionCopyToRemote,
		},
		{
			name:     "edited remotely",
			local:    ptr(entry(n, "f", 100, 1000*sec, core.KindFile)),
			remote:   ptr(entry(n, "f", 200, 2000*sec, core.KindFile)),
			baseline: bptr(base(n, "f", 100, 1000*sec, 100, 1000*sec)),
			want:     core.StatusModifiedRemote,
			wantAct:  core.ActionCopyToLocal,
		},
		{
			name:     "edited on both sides differently",
			local:    ptr(entry(n, "f", 200, 2000*sec, core.KindFile)),
			remote:   ptr(entry(n, "f", 300, 3000*sec, core.KindFile)),
			baseline: bptr(base(n, "f", 100, 1000*sec, 100, 1000*sec)),
			want:     core.StatusConflictModified,
			wantAct:  core.ActionConflict,
		},
		{
			name:     "edited on both sides to identical content",
			local:    ptr(entry(n, "f", 200, 2000*sec, core.KindFile)),
			remote:   ptr(entry(n, "f", 200, 2000*sec, core.KindFile)),
			baseline: bptr(base(n, "f", 100, 1000*sec, 100, 1000*sec)),
			want:     core.StatusSame,
			wantAct:  core.ActionNone,
		},
		{
			// The case the baseline exists for: without it this is
			// indistinguishable from "new on the remote side".
			name:     "deleted locally, untouched remotely",
			local:    nil,
			remote:   ptr(entry(n, "f", 100, 1000*sec, core.KindFile)),
			baseline: bptr(base(n, "f", 100, 1000*sec, 100, 1000*sec)),
			want:     core.StatusDeletedLocal,
			wantAct:  core.ActionNone, // propagation off by default
		},
		{
			name:     "deleted remotely, untouched locally",
			local:    ptr(entry(n, "f", 100, 1000*sec, core.KindFile)),
			remote:   nil,
			baseline: bptr(base(n, "f", 100, 1000*sec, 100, 1000*sec)),
			want:     core.StatusDeletedRemote,
			wantAct:  core.ActionNone,
		},
		{
			// The most dangerous case: either automatic choice destroys work.
			name:     "deleted remotely but edited locally",
			local:    ptr(entry(n, "f", 999, 9999*sec, core.KindFile)),
			remote:   nil,
			baseline: bptr(base(n, "f", 100, 1000*sec, 100, 1000*sec)),
			want:     core.StatusConflictDeleteModify,
			wantAct:  core.ActionConflict,
		},
		{
			name:     "deleted locally but edited remotely",
			local:    nil,
			remote:   ptr(entry(n, "f", 999, 9999*sec, core.KindFile)),
			baseline: bptr(base(n, "f", 100, 1000*sec, 100, 1000*sec)),
			want:     core.StatusConflictDeleteModify,
			wantAct:  core.ActionConflict,
		},
		{
			name:     "new locally, never synced",
			local:    ptr(entry(n, "f", 100, 1000*sec, core.KindFile)),
			remote:   nil,
			baseline: nil,
			want:     core.StatusNewLocal,
			wantAct:  core.ActionCopyToRemote,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var l, r []core.Entry
			if c.local != nil {
				l = append(l, *c.local)
			}
			if c.remote != nil {
				r = append(r, *c.remote)
			}
			opts := Options{IncludeSame: true}
			if c.baseline != nil {
				opts.Baseline = baselineMap(*c.baseline)
			} else {
				opts.Baseline = map[string]core.BaselineEntry{}
			}

			res := Compare(&scan.Result{Entries: l}, &scan.Result{Entries: r}, opts)
			if len(res.Rows) != 1 {
				t.Fatalf("want 1 row, got %d: %+v", len(res.Rows), res.Rows)
			}
			if res.Rows[0].Status != c.want {
				t.Errorf("status = %q, want %q (%s)", res.Rows[0].Status, c.want, res.Rows[0].Note)
			}
			if res.Rows[0].Action != c.wantAct {
				t.Errorf("action = %q, want %q", res.Rows[0].Action, c.wantAct)
			}
		})
	}
}

// Deletion propagation is opt-in. With it on, a detected deletion becomes a
// delete on the other side; with it off it is reported and nothing happens.
func TestDeletePropagationIsOptIn(t *testing.T) {
	n := match.New(core.CaseFold)
	local := &scan.Result{}
	remote := &scan.Result{Entries: []core.Entry{entry(n, "f", 100, 1000*sec, core.KindFile)}}
	bl := baselineMap(base(n, "f", 100, 1000*sec, 100, 1000*sec))

	off := Compare(local, remote, Options{Baseline: bl})
	if off.Rows[0].Action != core.ActionNone {
		t.Errorf("with propagation off, action should be none, got %q", off.Rows[0].Action)
	}

	on := Compare(local, remote, Options{Baseline: bl, PropagateDeletes: true})
	if on.Rows[0].Action != core.ActionDeleteRemote {
		t.Errorf("with propagation on, want delete_remote, got %q", on.Rows[0].Action)
	}
	if on.Rows[0].Status != core.StatusDeletedLocal {
		t.Errorf("status should still describe what happened, got %q", on.Rows[0].Status)
	}
}

// A path the baseline still lists but neither side has was deleted
// independently on both. It is not a difference, just a stale row to prune.
func TestStaleBaselineRowsAreReportedNotActedOn(t *testing.T) {
	n := match.New(core.CaseFold)
	res := Compare(&scan.Result{}, &scan.Result{},
		Options{Baseline: baselineMap(base(n, "gone", 1, 1, 1, 1))})

	if len(res.Rows) != 0 {
		t.Errorf("a path gone from both sides is not a difference, got %+v", res.Rows)
	}
	if len(res.Stale) != 1 || res.Stale[0] != n.Key("gone") {
		t.Errorf("it should be reported as stale, got %v", res.Stale)
	}
}

// A stored resolution applies only while both sides stay as they were when the
// user decided. Otherwise last week's "prefer local" silently discards an edit
// made remotely yesterday.
func TestResolutionIsVoidedWhenASideChanges(t *testing.T) {
	n := match.New(core.CaseFold)
	l := entry(n, "f", 200, 2000*sec, core.KindFile)
	r := entry(n, "f", 300, 3000*sec, core.KindFile)
	bl := baselineMap(base(n, "f", 100, 1000*sec, 100, 1000*sec))

	rec := core.NewResolutionRecord(n.Key("f"), core.ResolvePreferLocal, &l, &r)
	opts := Options{
		Baseline:    bl,
		Resolutions: map[string]core.ResolutionRecord{n.Key("f"): rec},
	}

	still := Compare(&scan.Result{Entries: []core.Entry{l}}, &scan.Result{Entries: []core.Entry{r}}, opts)
	if still.Rows[0].Action != core.ActionCopyToRemote || !still.Rows[0].Resolved {
		t.Errorf("a valid resolution should apply, got action %q resolved=%v",
			still.Rows[0].Action, still.Rows[0].Resolved)
	}

	// The remote side changes again after the decision.
	moved := entry(n, "f", 400, 4000*sec, core.KindFile)
	after := Compare(&scan.Result{Entries: []core.Entry{l}}, &scan.Result{Entries: []core.Entry{moved}}, opts)
	if after.Rows[0].Resolved {
		t.Error("a resolution must not survive a change on either side")
	}
	if after.Rows[0].Action != core.ActionConflict {
		t.Errorf("the conflict should re-open, got %q", after.Rows[0].Action)
	}
}

func ptr(e core.Entry) *core.Entry { return &e }

func bptr(b core.BaselineEntry) *core.BaselineEntry { return &b }
