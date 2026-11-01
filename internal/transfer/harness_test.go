package transfer

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/localfs"
	"github.com/sean5446/smb-sync/internal/state"
)

// The tests use real directories through localfs rather than an in-memory
// fake, because the behavior under test is filesystem behavior: rename
// semantics, partial writes, what survives a crash. A mock that agreed with my
// assumptions would prove nothing.

type fixture struct {
	t      *testing.T
	src    *localfs.Lister
	dst    *localfs.Lister
	srcDir string
	dstDir string
	db     *state.DB
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	srcDir := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	for _, d := range []string{srcDir, dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	src, err := localfs.Open(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := localfs.Open(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	db, err := state.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	return &fixture{t: t, src: src, dst: dst, srcDir: srcDir, dstDir: dstDir, db: db}
}

func (f *fixture) write(dir, rel, content string) {
	f.t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) read(dir, rel string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		f.t.Fatalf("reading %s: %v", rel, err)
	}
	return string(b)
}

func (f *fixture) exists(dir, rel string) bool {
	_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err == nil
}

// siblings lists the names next to a path, to assert no app debris is left.
func (f *fixture) siblings(dir, relDir string) []string {
	f.t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, filepath.FromSlash(relDir)))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func (f *fixture) engine(dst core.Store) *Engine {
	return &Engine{
		MappingID: 1,
		Local:     f.src,
		Remote:    dst,
		DB:        f.db,
		Sink:      events.Discard,
		Timeouts:  core.DefaultTimeouts(),
	}
}

func copyAction(rel string, bytes int64) core.PlanAction {
	return core.PlanAction{
		MatchKey: rel, DisplayPath: rel, Action: core.ActionCopyToRemote,
		Kind: core.KindFile, Status: core.ActionPending, BytesTotal: bytes,
	}
}

func plan(id string, actions ...core.PlanAction) *core.Plan {
	for i := range actions {
		actions[i].Seq = i
	}
	return &core.Plan{ID: id, MappingID: 1, Actions: actions, HasBaseline: true}
}

// faultStore wraps a Store and fails a chosen operation, to simulate a crash
// or an I/O error at an exact point in the staging sequence.
type faultStore struct {
	core.Store

	failRenameTo   string // fail Rename whose destination contains this
	failRenameFrom string // fail Rename whose source contains this
	failCreate     bool
	failStatfs     bool
	freeBytes      uint64
	useFreeBytes   bool
	shortWrite     bool // truncate writes, simulating a partial copy
}

func (f *faultStore) Rename(ctx context.Context, from, to string) error {
	if f.failRenameTo != "" && contains(to, f.failRenameTo) {
		return fmt.Errorf("simulated failure renaming to %s", to)
	}
	if f.failRenameFrom != "" && contains(from, f.failRenameFrom) {
		return fmt.Errorf("simulated failure renaming from %s", from)
	}
	return f.Store.Rename(ctx, from, to)
}

func (f *faultStore) Create(ctx context.Context, rel string, appendTo bool) (io.WriteCloser, error) {
	if f.failCreate {
		return nil, fmt.Errorf("simulated failure creating %s", rel)
	}
	w, err := f.Store.Create(ctx, rel, appendTo)
	if err != nil || !f.shortWrite {
		return w, err
	}
	return &truncatingWriter{w: w, limit: 3}, nil
}

func (f *faultStore) Statfs(ctx context.Context) (uint64, uint64, error) {
	if f.failStatfs {
		return 0, 0, fmt.Errorf("simulated failure reading free space")
	}
	if f.useFreeBytes {
		return f.freeBytes * 2, f.freeBytes, nil
	}
	return f.Store.Statfs(ctx)
}

// truncatingWriter writes only the first few bytes, then silently reports
// success for the rest: a partial copy that does not announce itself.
type truncatingWriter struct {
	w       io.WriteCloser
	limit   int
	written int
}

func (t *truncatingWriter) Write(p []byte) (int, error) {
	remaining := t.limit - t.written
	if remaining <= 0 {
		return len(p), nil
	}
	if remaining > len(p) {
		remaining = len(p)
	}
	n, err := t.w.Write(p[:remaining])
	t.written += n
	if err != nil {
		return n, err
	}
	return len(p), nil
}

func (t *truncatingWriter) Close() error { return t.w.Close() }

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}
