// Package scan walks an endpoint and produces entries.
//
// The walk is written once against core.Lister, so local and SMB endpoints
// share the traversal, the worker pool, and the watchdog. A local-to-local
// mapping is therefore not a special mode, and the whole scanner is testable
// with no network.
package scan

import (
	"context"
	"fmt"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/match"
)

// DefaultExcludes are filesystem debris and app-owned names.
//
// Every entry is a name the operating system, the NAS firmware or this program
// owns. None of them is a name a person would give a file, which is the test
// for belonging here: patterns that could plausibly match someone's own work
// are a mapping's own --exclude, not a default they never asked for.
//
// Trash matters more than the rest. A share's deleted-items folder holds
// exactly the files the user got rid of, so comparing it proposes copying them
// back, and with delete propagation on, a tidy-up on one side turns into a
// deletion spree on the other. Each platform spells it differently and all the
// spellings turn up on a share that more than one kind of machine has touched.
var DefaultExcludes = []string{
	"Thumbs.db",
	".DS_Store",
	"desktop.ini",
	"System Volume Information",
	"lost+found",

	// Trash, by platform. ".Trash-1000" is the freedesktop spelling on a
	// volume that is not the user's own disk: the suffix is their numeric uid,
	// so it is a different name for every account that has used the share.
	"$RECYCLE.BIN",
	"RECYCLER",
	".Trash",
	".Trash-*",
	".Trashes",
	"#recycle",

	// macOS and netatalk sidecars, and Synology's own index directories, which
	// appear beside every folder on a Synology share.
	".Spotlight-V100",
	".DocumentRevisions-V100",
	".TemporaryItems",
	".fseventsd",
	".AppleDouble",
	".AppleDB",
	".AppleDesktop",
	"@eaDir",

	// App-owned staging and backup files. The infix is distinctive on purpose:
	// a generic "*.bak" pattern would hide the user's own backups.
	".sync-trash",
	"*.smbsync-cp-*",
	"*.smbsync-bak-*",
}

type Options struct {
	Timeouts       core.Timeouts
	Workers        int
	Excludes       []string
	FollowSymlinks bool
	// Target selects which platform's filename rules paths are validated
	// against. It is the *destination*'s platform, not the one we run on.
	Target match.Target

	// Subpath scopes the walk to one subtree, relative to the endpoint root.
	//
	// This is the common case rather than an optimization: scan cost is one
	// round trip per directory, so a folder with 500 directories costs about
	// 2.3 s where a whole share can cost 85 s. Produced paths stay relative to
	// the mapping root, not to Subpath, so keys remain comparable with the
	// baseline and with unscoped scans.
	Subpath string
}

func (o Options) workers() int {
	if o.Workers > 0 {
		return o.Workers
	}
	// 16 by default, measured rather than guessed. Scan cost is one round trip
	// per directory, so this is latency-bound and parallelises well: on the
	// reference server, scanning 19,434 directories took 5m02s with 1 worker,
	// 48s with 8, and 31s with 16. Past 16 the returns fall off sharply (32
	// workers 25s, 48 workers 23s), and these are shared home servers where
	// flooding the queue degrades everyone else. 16 captures about
	// three-quarters of the achievable speedup at a third of the concurrency.
	//
	// All workers share one SMB session, issuing concurrent requests on it,
	// rather than opening 16 connections.
	return 16
}

// Skip is an entry the scan refused, with the reason. Skips are reported, never
// silently dropped: a permission error or an unsafe name must not look like a
// deletion to the classifier.
type Skip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type Result struct {
	Side       core.Side         `json:"side"`
	Source     string            `json:"source"`
	Subpath    string            `json:"subpath,omitempty"`
	Entries    []core.Entry      `json:"entries"`
	Collisions []match.Collision `json:"collisions,omitempty"`
	Skipped    []Skip            `json:"skipped,omitempty"`
	Dirs       int64             `json:"dirs"`
	Files      int64             `json:"files"`
	Bytes      int64             `json:"bytes"`
	Duration   time.Duration     `json:"duration_ns"`
}

// Walk scans an endpoint.
//
// It returns an error only when the scan as a whole failed. Individual
// unreadable directories become Skips so that one bad subtree does not discard
// an otherwise good scan.
func Walk(ctx context.Context, l core.Lister, n match.Normalizer, opts Options, sink events.Sink, side core.Side) (*Result, error) {
	if sink == nil {
		sink = events.Discard
	}
	started := time.Now()
	res := &Result{Side: side, Source: l.Describe(), Subpath: match.Clean(opts.Subpath)}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var lastProgress atomic.Int64
	lastProgress.Store(time.Now().UnixNano())

	stall := opts.Timeouts.ScanStall
	if stall <= 0 {
		stall = core.DefaultTimeouts().ScanStall
	}
	// The watchdog is progress-based, not a total runtime limit. A scan of this
	// library may legitimately run for a long time; what it may not do is stop
	// finishing directories.
	watchdogDone := make(chan struct{})
	go func() {
		defer close(watchdogDone)
		t := time.NewTicker(stall / 4)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				idle := time.Since(time.Unix(0, lastProgress.Load()))
				if idle >= stall {
					cancel(fmt.Errorf("%w: no directory completed in %s", core.ErrStalled, idle.Truncate(time.Second)))
					return
				}
			}
		}
	}()

	var mu sync.Mutex
	excludes := opts.Excludes
	if excludes == nil {
		excludes = DefaultExcludes
	}

	sink.Emit(events.Event{Type: events.ScanStarted, Phase: events.PhaseScan,
		Side: string(side), Message: l.Describe(), At: started})

	root := match.Clean(opts.Subpath)
	if root != "" {
		if err := match.ValidateRelPath(root, opts.Target); err != nil {
			return res, fmt.Errorf("invalid --path: %w", err)
		}
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(opts.workers())

	var walkDir func(rel string) error
	walkDir = func(rel string) error {
		entries, err := l.ListDir(gctx, rel)
		if err != nil {
			if gctx.Err() != nil {
				return err
			}
			// One unreadable directory is a skip, not a failed scan.
			mu.Lock()
			res.Skipped = append(res.Skipped, Skip{Path: rel, Reason: err.Error()})
			mu.Unlock()
			return nil
		}

		lastProgress.Store(time.Now().UnixNano())

		var subdirs []string
		for _, de := range entries {
			if excluded(de.Name, excludes) {
				continue
			}
			// Validate the name as a single component *before* joining it.
			// After the join an injected separator is indistinguishable from a
			// legitimate nested path.
			if err := match.ValidateName(de.Name, opts.Target); err != nil {
				reported := de.Name
				if rel != "" {
					reported = rel + "/" + de.Name
				}
				mu.Lock()
				res.Skipped = append(res.Skipped, Skip{Path: reported, Reason: err.Error()})
				mu.Unlock()
				continue
			}

			relPath := de.Name
			if rel != "" {
				relPath = rel + "/" + de.Name
			}

			if err := match.ValidateRelPath(relPath, opts.Target); err != nil {
				mu.Lock()
				res.Skipped = append(res.Skipped, Skip{Path: relPath, Reason: err.Error()})
				mu.Unlock()
				continue
			}

			e := core.Entry{
				MatchKey:     n.Key(relPath),
				DisplayPath:  relPath,
				Kind:         de.Kind,
				Size:         de.Size,
				MTimeNS:      de.MTimeNS,
				CreateTimeNS: de.CreateTimeNS,
				Attrs:        de.Attrs,
				FileID:       de.FileID,
			}

			mu.Lock()
			res.Entries = append(res.Entries, e)
			switch de.Kind {
			case core.KindDir:
				res.Dirs++
			case core.KindFile:
				res.Files++
				res.Bytes += de.Size
			}
			files, dirs := res.Files, res.Dirs
			mu.Unlock()

			sink.Emit(events.Event{Type: events.ScanProgress, Phase: events.PhaseScan,
				Side: string(side), Path: relPath, FilesDone: files, DirsDone: dirs,
				At: time.Now()})

			switch de.Kind {
			case core.KindDir:
				subdirs = append(subdirs, relPath)
			case core.KindSymlink:
				// Not followed by default. A symlink or reparse point on the far
				// side is a way out of the mapping root, so descending into one
				// needs an explicit opt-in.
				if opts.FollowSymlinks {
					subdirs = append(subdirs, relPath)
				}
			}
		}

		for _, d := range subdirs {
			d := d
			// Spawn if a worker slot is free, otherwise recurse inline. That
			// bounds concurrency without an unbounded queue and without the
			// deadlock a fixed worker pool over a channel would risk.
			if !g.TryGo(func() error { return walkDir(d) }) {
				if err := walkDir(d); err != nil {
					return err
				}
			}
		}
		return nil
	}

	g.Go(func() error { return walkDir(root) })
	err := g.Wait()
	cancel(nil)
	<-watchdogDone

	res.Duration = time.Since(started)

	if err != nil {
		if cause := context.Cause(ctx); cause != nil && cause != context.Canceled {
			sink.Emit(events.Event{Type: events.ScanError, Phase: events.PhaseScan,
				Side: string(side), Error: cause.Error(), At: time.Now()})
			return res, cause
		}
		sink.Emit(events.Event{Type: events.ScanError, Phase: events.PhaseScan,
			Side: string(side), Error: err.Error(), At: time.Now()})
		return res, err
	}

	byKey, collisions := match.Index(res.Entries)
	res.Collisions = collisions
	if len(collisions) > 0 {
		// Rebuild the entry list without colliding keys: under a folding policy
		// neither side can be synced safely, so they are reported and excluded
		// rather than resolved arbitrarily.
		kept := make([]core.Entry, 0, len(byKey))
		for _, e := range res.Entries {
			if _, ok := byKey[e.MatchKey]; ok {
				kept = append(kept, e)
			}
		}
		res.Entries = kept
	}

	sink.Emit(events.Event{Type: events.ScanDone, Phase: events.PhaseScan,
		Side: string(side), FilesDone: res.Files, DirsDone: res.Dirs,
		BytesDone: res.Bytes, At: time.Now()})
	return res, nil
}

// excluded matches a base name against exclusion patterns.
func excluded(name string, patterns []string) bool {
	for _, p := range patterns {
		if strings.EqualFold(name, p) {
			return true
		}
		if ok, err := path.Match(p, name); err == nil && ok {
			return true
		}
	}
	return false
}
