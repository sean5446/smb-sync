package scan

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/match"
)

func fastTimeouts() core.Timeouts {
	t := core.DefaultTimeouts()
	t.ScanStall = 200 * time.Millisecond
	return t
}

func TestWalkCollectsTree(t *testing.T) {
	l := &fakeLister{tree: map[string][]core.DirEntry{
		"":              {dir("Movies"), file("readme.txt", 10, 100)},
		"Movies":        {dir("Action"), file("a.mkv", 1000, 200)},
		"Movies/Action": {file("b.mkv", 2000, 300)},
	}}

	res, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts()}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatalf("walk: %v", err)
	}

	want := []string{"Movies", "Movies/Action", "Movies/Action/b.mkv", "Movies/a.mkv", "readme.txt"}
	if got := paths(res.Entries); !reflect.DeepEqual(got, want) {
		t.Errorf("entries = %v, want %v", got, want)
	}
	if res.Files != 3 || res.Dirs != 2 {
		t.Errorf("counts: files=%d dirs=%d, want 3 and 2", res.Files, res.Dirs)
	}
	if res.Bytes != 3010 {
		t.Errorf("bytes = %d, want 3010", res.Bytes)
	}
}

// The headline requirement: a wedged server must become a named error, not a
// freeze. This is the failure mode that makes Meld and Unison unusable here.
func TestWalkStalledServerBecomesAnError(t *testing.T) {
	l := &fakeLister{block: true, tree: map[string][]core.DirEntry{"": {dir("Movies")}}}

	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		_, err = Walk(context.Background(), l, match.New(core.CaseFold),
			Options{Timeouts: fastTimeouts()}, events.Discard, core.SideRemote)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("walk did not return: a stalled server must not hang the scan")
	}

	if !errors.Is(err, core.ErrStalled) {
		t.Fatalf("want ErrStalled, got %v", err)
	}
	if !strings_Contains(err.Error(), "no directory completed") {
		t.Errorf("error should say why it fired, got %q", err)
	}
}

func TestWalkCancellationIsPrompt(t *testing.T) {
	l := &fakeLister{block: true, tree: map[string][]core.DirEntry{"": {dir("Movies")}}}
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		_, err := Walk(ctx, l, match.New(core.CaseFold),
			Options{Timeouts: core.DefaultTimeouts()}, events.Discard, core.SideRemote)
		done <- err
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled walk should return an error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel must interrupt a blocked listing")
	}
}

func TestWalkSkipsUnreadableDirectoryWithoutFailingScan(t *testing.T) {
	l := &fakeLister{
		tree: map[string][]core.DirEntry{
			"":     {dir("Good"), dir("Bad")},
			"Good": {file("a.mkv", 1, 1)},
			"Bad":  {},
		},
		failDirs: map[string]string{"Bad": "permission denied"},
	}

	res, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts()}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatalf("one unreadable directory must not fail the whole scan: %v", err)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Path != "Bad" {
		t.Errorf("want Bad reported as skipped, got %+v", res.Skipped)
	}
	// Crucially the good subtree still scanned, and the bad one is reported
	// rather than silently looking empty (which would read as a deletion).
	if res.Files != 1 {
		t.Errorf("want the readable subtree scanned, got %d files", res.Files)
	}
}

func TestWalkExcludesDebris(t *testing.T) {
	l := &fakeLister{tree: map[string][]core.DirEntry{
		"": {file("Thumbs.db", 1, 1), file(".DS_Store", 1, 1), file("keep.mkv", 1, 1), dir(".sync-trash")},
	}}
	res, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts()}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Entries); !reflect.DeepEqual(got, []string{"keep.mkv"}) {
		t.Errorf("entries = %v, want only keep.mkv", got)
	}
}

// A share's trash holds precisely the files the user threw away. Comparing it
// proposes copying them back, and with delete propagation on, emptying the
// trash on one side proposes deleting live files on the other. Every platform
// spells it differently and a share that two kinds of machine have touched
// carries more than one spelling at once.
func TestWalkExcludesEveryPlatformsTrash(t *testing.T) {
	bins := []string{
		".Trash-1000", ".Trash-1001", ".Trash", ".Trashes", // linux, macOS
		"$RECYCLE.BIN", "RECYCLER", // windows
		"#recycle", "@eaDir", // synology
		"lost+found",
	}
	entries := []core.DirEntry{file("keep.mkv", 1, 1)}
	for _, b := range bins {
		entries = append(entries, dir(b))
	}

	l := &fakeLister{tree: map[string][]core.DirEntry{"": entries}}
	res, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts()}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Entries); !reflect.DeepEqual(got, []string{"keep.mkv"}) {
		t.Errorf("entries = %v, want only keep.mkv; a trash folder reached the comparison", got)
	}
}

// The defaults must not reach past the names the system owns. ".Trash-*" is
// the freedesktop spelling and nothing else should answer to it.
func TestWalkKeepsFilesWhoseNamesMerelyResembleDebris(t *testing.T) {
	keep := []string{
		"Trash", "trash.txt", "My .Trash notes.md", "Trash-1000.txt",
		"recycle.csv", "eaDir", "desktop.ini.bak", "found",
	}
	var entries []core.DirEntry
	for _, k := range keep {
		entries = append(entries, file(k, 1, 1))
	}

	l := &fakeLister{tree: map[string][]core.DirEntry{"": entries}}
	res, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts()}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatal(err)
	}
	got := paths(res.Entries)
	sort.Strings(got)
	want := append([]string(nil), keep...)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("entries = %v, want %v; a default swallowed a user's own file", got, want)
	}
}

func TestWalkDoesNotFollowSymlinksByDefault(t *testing.T) {
	l := &fakeLister{tree: map[string][]core.DirEntry{
		"":       {symlink("escape")},
		"escape": {file("secret", 1, 1)},
	}}
	res, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts()}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatal(err)
	}
	// The link is recorded, but not descended into: following it is a way out
	// of the mapping root.
	if got := paths(res.Entries); !reflect.DeepEqual(got, []string{"escape"}) {
		t.Errorf("entries = %v, want only the link itself", got)
	}
}

func TestWalkRejectsUnsafeNames(t *testing.T) {
	l := &fakeLister{tree: map[string][]core.DirEntry{
		"": {file("..", 1, 1), file("ok.mkv", 1, 1), file("a/b", 1, 1)},
	}}
	res, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts(), Target: match.TargetWindows}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(res.Entries); !reflect.DeepEqual(got, []string{"ok.mkv"}) {
		t.Errorf("entries = %v, want only ok.mkv", got)
	}
	if len(res.Skipped) != 2 {
		t.Errorf("unsafe names must be reported, got %+v", res.Skipped)
	}
}

func TestWalkWithholdsCollidingEntries(t *testing.T) {
	l := &fakeLister{tree: map[string][]core.DirEntry{
		"": {file("A.mkv", 1, 1), file("a.mkv", 2, 2), file("b.mkv", 3, 3)},
	}}
	res, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts()}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Collisions) != 1 {
		t.Fatalf("want 1 collision, got %+v", res.Collisions)
	}
	if got := paths(res.Entries); !reflect.DeepEqual(got, []string{"b.mkv"}) {
		t.Errorf("colliding entries must be withheld, got %v", got)
	}
}

func TestWalkRespectsWorkerLimit(t *testing.T) {
	tree := map[string][]core.DirEntry{"": nil}
	for i := 0; i < 20; i++ {
		name := string(rune('a' + i))
		tree[""] = append(tree[""], dir(name))
		tree[name] = []core.DirEntry{file("f", 1, 1)}
	}
	l := &fakeLister{tree: tree, delay: 20 * time.Millisecond}

	_, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: core.DefaultTimeouts(), Workers: 3}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatal(err)
	}
	if l.maxPara > 3 {
		t.Errorf("concurrency reached %d, limit was 3", l.maxPara)
	}
	if l.maxPara < 2 {
		t.Errorf("concurrency never exceeded %d; the pool is not working", l.maxPara)
	}
}

func strings_Contains(s, sub string) bool {
	return len(s) >= len(sub) && (len(sub) == 0 || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// Scoped scanning is the common case: scan cost is one round trip per
// directory, so scanning one folder instead of a whole share is the difference
// between seconds and minutes. Paths must stay relative to the mapping root so
// they remain comparable with the baseline and with unscoped scans.
func TestWalkScopedToSubpath(t *testing.T) {
	l := &fakeLister{tree: map[string][]core.DirEntry{
		"":              {dir("Movies"), dir("Shows"), file("root.txt", 1, 1)},
		"Movies":        {dir("Action"), file("a.mkv", 1, 1)},
		"Movies/Action": {file("b.mkv", 2, 2)},
		"Shows":         {file("s.mkv", 3, 3)},
	}}

	res, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts(), Subpath: "Movies"}, events.Discard, core.SideLocal)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"Movies/Action", "Movies/Action/b.mkv", "Movies/a.mkv"}
	if got := paths(res.Entries); !reflect.DeepEqual(got, want) {
		t.Errorf("entries = %v, want %v", got, want)
	}
	// The siblings outside the scope must not have been listed at all: not
	// listed and filtered, but never requested.
	if _, asked := l.tree["Shows"]; asked && l.calls > 2 {
		if l.calls != 2 {
			t.Errorf("scoped walk made %d listings; it should only visit Movies and Movies/Action", l.calls)
		}
	}
}

func TestWalkRejectsUnsafeSubpath(t *testing.T) {
	l := &fakeLister{tree: map[string][]core.DirEntry{"": nil}}
	_, err := Walk(context.Background(), l, match.New(core.CaseFold),
		Options{Timeouts: fastTimeouts(), Subpath: "../etc"}, events.Discard, core.SideLocal)
	if err == nil {
		t.Fatal("a subpath that escapes the root must be rejected")
	}
}
