package scan

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
)

// fakeLister serves a directory tree from a map, so the walker, the worker
// pool, and the watchdog are all testable with no network and no disk.
//
// This is the payoff of writing the walk against core.Lister: the same code
// path that scans an SMB share is exercised here.
type fakeLister struct {
	tree map[string][]core.DirEntry

	// delay is applied to every listing, to exercise concurrency.
	delay time.Duration
	// block makes ListDir wait for cancellation, simulating a wedged server.
	block bool
	// failDirs return an error instead of a listing.
	failDirs map[string]string

	mu       sync.Mutex
	maxDepth int
	calls    int
	inFlight int
	maxPara  int
}

func (f *fakeLister) Describe() string { return "fake://tree" }
func (f *fakeLister) Close() error     { return nil }

func (f *fakeLister) ListDir(ctx context.Context, relDir string) ([]core.DirEntry, error) {
	f.mu.Lock()
	f.calls++
	f.inFlight++
	if f.inFlight > f.maxPara {
		f.maxPara = f.inFlight
	}
	if d := strings.Count(relDir, "/") + 1; relDir != "" && d > f.maxDepth {
		f.maxDepth = d
	}
	f.mu.Unlock()

	defer func() {
		f.mu.Lock()
		f.inFlight--
		f.mu.Unlock()
	}()

	if f.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if msg, ok := f.failDirs[relDir]; ok {
		return nil, errString(msg)
	}
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.tree[relDir], nil
}

type errString string

func (e errString) Error() string { return string(e) }

func dir(name string) core.DirEntry {
	return core.DirEntry{Name: name, Kind: core.KindDir, MTimeNS: 1}
}

func file(name string, size int64, mtime int64) core.DirEntry {
	return core.DirEntry{Name: name, Kind: core.KindFile, Size: size, MTimeNS: mtime}
}

func symlink(name string) core.DirEntry {
	return core.DirEntry{Name: name, Kind: core.KindSymlink, MTimeNS: 1}
}

func paths(entries []core.Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.DisplayPath)
	}
	sort.Strings(out)
	return out
}
