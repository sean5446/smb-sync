package state

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/sean5446/smb-sync/internal/core"
)

func openTest(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestMigrationsAreIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")

	db, err := Open(path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	v1, err := db.Version(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Reopening must not re-run migrations or fail.
	db2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	v2, err := db2.Version(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v1 != v2 {
		t.Errorf("version changed on reopen: %d -> %d", v1, v2)
	}
	if v1 != len(migrations) {
		t.Errorf("version = %d, want %d", v1, len(migrations))
	}
}

// A database written by a newer binary must not be opened and silently
// mishandled. Refusing is the only safe response.
func TestRefusesFutureSchemaVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(
		`INSERT INTO schema_version (version, applied_at) VALUES (?, ?)`,
		len(migrations)+5, 1); err != nil {
		t.Fatal(err)
	}
	db.Close()

	if _, err := Open(path); err == nil {
		t.Fatal("opening a database from a newer binary must fail loudly")
	}
}

func TestBaselineRoundTrip(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()

	entries := []core.BaselineEntry{
		{MatchKey: "movies/a.mkv", LocalDisplayPath: "Movies/A.mkv", LocalKind: core.KindFile,
			LocalSize: 100, LocalMTimeNS: 1000, RemoteDisplayPath: "Movies/a.mkv",
			RemoteKind: core.KindFile, RemoteSize: 100, RemoteMTimeNS: 1000, SyncedAt: 5},
		{MatchKey: "music/b.mp3", LocalDisplayPath: "Music/B.mp3", LocalKind: core.KindFile,
			LocalSize: 200, LocalMTimeNS: 2000, SyncedAt: 5},
	}
	if err := db.PutBaseline(ctx, 1, entries); err != nil {
		t.Fatal(err)
	}

	got, err := db.LoadBaseline(ctx, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 rows, got %d", len(got))
	}
	a := got["movies/a.mkv"]
	if a.LocalDisplayPath != "Movies/A.mkv" || a.RemoteDisplayPath != "Movies/a.mkv" {
		t.Errorf("display paths must survive the round trip, got %+v", a)
	}
	if a.LocalSize != 100 || a.RemoteMTimeNS != 1000 {
		t.Errorf("metadata lost: %+v", a)
	}

	// Upsert, not duplicate.
	entries[0].LocalSize = 999
	if err := db.PutBaseline(ctx, 1, entries[:1]); err != nil {
		t.Fatal(err)
	}
	got, _ = db.LoadBaseline(ctx, 1, "")
	if len(got) != 2 {
		t.Errorf("re-putting a row must update it, not duplicate: %d rows", len(got))
	}
	if got["movies/a.mkv"].LocalSize != 999 {
		t.Error("update did not take effect")
	}

	// Mappings must not see each other's baselines.
	other, err := db.LoadBaseline(ctx, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 0 {
		t.Errorf("mapping 2 should have no baseline, got %d rows", len(other))
	}
}

// Scoping is a correctness requirement, not an optimization. A scan of one
// folder compared against the whole baseline would see every path outside that
// folder as missing from both sides and report the rest of the library as
// deleted.
func TestLoadBaselineScopedToSubtree(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()

	keys := []string{
		"movies", "movies/a.mkv", "movies/action/b.mkv",
		"music/c.mp3", "moviesextra/d.mkv", // sibling with a shared prefix
	}
	var entries []core.BaselineEntry
	for _, k := range keys {
		entries = append(entries, core.BaselineEntry{MatchKey: k, SyncedAt: 1})
	}
	if err := db.PutBaseline(ctx, 1, entries); err != nil {
		t.Fatal(err)
	}

	got, err := db.LoadBaseline(ctx, 1, "movies")
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{"movies": true, "movies/a.mkv": true, "movies/action/b.mkv": true}
	if len(got) != len(want) {
		t.Fatalf("want %d rows, got %d: %v", len(want), len(got), keysOf(got))
	}
	for k := range want {
		if _, ok := got[k]; !ok {
			t.Errorf("missing %q", k)
		}
	}
	// "moviesextra/d.mkv" shares a prefix but is not in the subtree. A naive
	// LIKE 'movies%' would wrongly include it.
	if _, ok := got["moviesextra/d.mkv"]; ok {
		t.Error("a sibling sharing a name prefix must not be included")
	}
}

// A path containing LIKE wildcards must not widen its own scope query.
func TestScopedLoadEscapesLikeWildcards(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()

	if err := db.PutBaseline(ctx, 1, []core.BaselineEntry{
		{MatchKey: "a%b/inside.mkv", SyncedAt: 1},
		{MatchKey: "axxb/outside.mkv", SyncedAt: 1},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := db.LoadBaseline(ctx, 1, "a%b")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["axxb/outside.mkv"]; ok {
		t.Error("'%' in a path must be escaped, not treated as a wildcard")
	}
	if _, ok := got["a%b/inside.mkv"]; !ok {
		t.Error("the real subtree should still match")
	}
}

func TestClearAndDeleteBaseline(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()

	if err := db.PutBaseline(ctx, 1, []core.BaselineEntry{
		{MatchKey: "a", SyncedAt: 1}, {MatchKey: "b", SyncedAt: 1}, {MatchKey: "c", SyncedAt: 1},
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.DeleteBaseline(ctx, 1, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	n, _ := db.BaselineCount(ctx, 1)
	if n != 1 {
		t.Errorf("after deleting 2 of 3, want 1, got %d", n)
	}

	if err := db.ClearBaseline(ctx, 1); err != nil {
		t.Fatal(err)
	}
	n, _ = db.BaselineCount(ctx, 1)
	if n != 0 {
		t.Errorf("after clear, want 0, got %d", n)
	}
}

func TestResolutionRoundTrip(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()

	l := &core.Entry{Size: 100, MTimeNS: 1000}
	r := &core.Entry{Size: 200, MTimeNS: 2000}
	rec := core.NewResolutionRecord("movies/a.mkv", core.ResolvePreferLocal, l, r)

	if err := db.PutResolution(ctx, 1, rec); err != nil {
		t.Fatal(err)
	}
	got, err := db.LoadResolutions(ctx, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	g, ok := got["movies/a.mkv"]
	if !ok {
		t.Fatal("resolution not stored")
	}
	if g.Resolution != core.ResolvePreferLocal {
		t.Errorf("resolution = %q", g.Resolution)
	}
	if !g.Valid(l, r, 0) {
		t.Error("should still be valid against the state it was recorded for")
	}
	if g.Valid(&core.Entry{Size: 999, MTimeNS: 1000}, r, 0) {
		t.Error("must be void once the local side changes")
	}

	if err := db.DeleteResolution(ctx, 1, "movies/a.mkv"); err != nil {
		t.Fatal(err)
	}
	got, _ = db.LoadResolutions(ctx, 1, "")
	if len(got) != 0 {
		t.Error("resolution not deleted")
	}
}

func TestPlanRoundTrip(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()

	p := &core.Plan{
		ID: "plan-1", MappingID: 1, Subpath: "Movies", CreatedAt: 42, HasBaseline: true,
		Actions: []core.PlanAction{
			{Seq: 0, MatchKey: "movies", DisplayPath: "Movies", Action: core.ActionCopyToRemote,
				Kind: core.KindDir, Status: core.ActionPending},
			{Seq: 1, MatchKey: "movies/a.mkv", DisplayPath: "Movies/A.mkv",
				Action: core.ActionCopyToRemote, Kind: core.KindFile,
				Status: core.ActionPending, BytesTotal: 1234},
		},
		Summary: core.PlanSummary{CopyToRemote: 2, BytesToCopy: 1234},
	}
	if err := db.SavePlan(ctx, p); err != nil {
		t.Fatal(err)
	}

	got, err := db.GetPlan(ctx, "plan-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.MappingID != 1 || got.Subpath != "Movies" {
		t.Errorf("plan metadata lost: %+v", got)
	}
	if len(got.Actions) != 2 {
		t.Fatalf("want 2 actions, got %d", len(got.Actions))
	}
	// Order is part of the contract: parents before children.
	if got.Actions[0].Seq != 0 || got.Actions[0].DisplayPath != "Movies" {
		t.Errorf("actions must come back in sequence order, got %+v", got.Actions)
	}
	if got.Actions[1].BytesTotal != 1234 {
		t.Errorf("byte totals lost: %+v", got.Actions[1])
	}
	if got.Summary.BytesToCopy != 1234 {
		t.Errorf("summary lost: %+v", got.Summary)
	}

	if _, err := db.GetPlan(ctx, "nope"); err == nil {
		t.Error("missing plan should error")
	}
}

func keysOf(m map[string]core.BaselineEntry) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
