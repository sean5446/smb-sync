package diff

import (
	"testing"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/match"
	"github.com/sean5446/smb-sync/internal/scan"
)

func entry(n match.Normalizer, path string, size, mtime int64, kind core.Kind) core.Entry {
	return core.Entry{
		MatchKey: n.Key(path), DisplayPath: path, Kind: kind, Size: size, MTimeNS: mtime,
	}
}

func side(entries ...core.Entry) *scan.Result {
	return &scan.Result{Entries: entries}
}

func statusOf(res *Result, path string) core.Status {
	for _, r := range res.Rows {
		if r.Path == path {
			return r.Status
		}
	}
	return ""
}

func TestCompareClassifications(t *testing.T) {
	n := match.New(core.CaseFold)
	const sec = int64(time.Second)

	local := side(
		entry(n, "both_same.mkv", 100, 1000*sec, core.KindFile),
		entry(n, "only_local.mkv", 100, 1000*sec, core.KindFile),
		entry(n, "size_differs.mkv", 100, 1000*sec, core.KindFile),
		entry(n, "time_differs.mkv", 100, 1000*sec, core.KindFile),
		entry(n, "within_tolerance.mkv", 100, 1000*sec, core.KindFile),
		entry(n, "type_clash", 100, 1000*sec, core.KindFile),
	)
	remote := side(
		entry(n, "both_same.mkv", 100, 1000*sec, core.KindFile),
		entry(n, "only_remote.mkv", 100, 1000*sec, core.KindFile),
		entry(n, "size_differs.mkv", 200, 1000*sec, core.KindFile),
		entry(n, "time_differs.mkv", 100, 9999*sec, core.KindFile),
		// One second apart: inside the default 2s tolerance, which exists
		// because FAT keeps 2-second resolution.
		entry(n, "within_tolerance.mkv", 100, 1001*sec, core.KindFile),
		entry(n, "type_clash", 0, 1000*sec, core.KindDir),
	)

	res := Compare(local, remote, Options{IncludeSame: true})

	want := map[string]core.Status{
		"both_same.mkv":   core.StatusSame,
		"only_local.mkv":  core.StatusNewLocal,
		"only_remote.mkv": core.StatusNewRemote,
		// With no baseline there is nothing to say which side changed, so a
		// file differing on both sides is a conflict rather than a directional
		// "modified". That distinction is the whole point of the baseline.
		"size_differs.mkv":     core.StatusConflictModified,
		"time_differs.mkv":     core.StatusConflictModified,
		"within_tolerance.mkv": core.StatusSame,
		"type_clash":           core.StatusTypeConflict,
	}
	for path, wantStatus := range want {
		if got := statusOf(res, path); got != wantStatus {
			t.Errorf("%s: got %q, want %q", path, got, wantStatus)
		}
	}
	if !res.Differences {
		t.Error("Differences should be true when anything differs")
	}
}

// Without a baseline a one-sided file is an addition and never a deletion.
// Inferring deletions from one scan is what makes stateless two-way sync
// unsafe, and it must not be possible in Phase 1.
func TestCompareNeverInfersDeletions(t *testing.T) {
	n := match.New(core.CaseFold)
	res := Compare(
		side(entry(n, "a.mkv", 1, 1, core.KindFile)),
		side(),
		Options{},
	)
	if len(res.Rows) != 1 {
		t.Fatalf("want 1 row, got %d", len(res.Rows))
	}
	if res.Rows[0].Status != core.StatusNewLocal {
		t.Errorf("a one-sided file must be an addition, got %q", res.Rows[0].Status)
	}
}

func TestCompareFoldsCaseAcrossSides(t *testing.T) {
	n := match.New(core.CaseFold)
	res := Compare(
		side(entry(n, "Movies/A.mkv", 100, 1000, core.KindFile)),
		side(entry(n, "movies/a.mkv", 100, 1000, core.KindFile)),
		Options{IncludeSame: true},
	)
	if len(res.Rows) != 1 {
		t.Fatalf("case-only spelling differences must match as one file, got %d rows", len(res.Rows))
	}
	if res.Rows[0].Status != core.StatusSame {
		t.Errorf("want same, got %q", res.Rows[0].Status)
	}
	if res.Rows[0].Note == "" {
		t.Error("the differing spelling should be reported in a note")
	}
	if res.Differences {
		t.Error("a case-only spelling difference on identical content is not a difference to sync")
	}
}

func TestCompareSensitivePolicyKeepsCaseDistinct(t *testing.T) {
	n := match.New(core.CaseSensitive)
	res := Compare(
		side(entry(n, "Movies/A.mkv", 100, 1000, core.KindFile)),
		side(entry(n, "movies/a.mkv", 100, 1000, core.KindFile)),
		Options{},
	)
	if len(res.Rows) != 2 {
		t.Fatalf("sensitive policy must treat these as two files, got %d rows", len(res.Rows))
	}
}

func TestCompareHidesSameByDefault(t *testing.T) {
	n := match.New(core.CaseFold)
	e := entry(n, "a.mkv", 1, 1, core.KindFile)
	res := Compare(side(e), side(e), Options{})
	if len(res.Rows) != 0 {
		t.Errorf("unchanged rows should be hidden by default, got %d", len(res.Rows))
	}
	if res.Summary.Same != 1 {
		t.Errorf("hidden rows must still be counted, got %d", res.Summary.Same)
	}
	if res.Differences {
		t.Error("identical trees are not differences")
	}
}

func TestCompareSurfacesCollisions(t *testing.T) {
	n := match.New(core.CaseFold)
	l := side(entry(n, "b.mkv", 1, 1, core.KindFile))
	l.Collisions = []match.Collision{{MatchKey: "a.mkv", Paths: []string{"A.mkv", "a.mkv"}}}
	res := Compare(l, side(), Options{})

	if statusOf(res, "A.mkv") != core.StatusCollision {
		t.Errorf("collisions must appear in the diff, got rows %+v", res.Rows)
	}
	if res.Summary.Collision != 1 {
		t.Errorf("collision count = %d, want 1", res.Summary.Collision)
	}
}
