package diff

import (
	"github.com/sean5446/smb-sync/internal/core"
)

// classify decides the status of one path from three observations: what is on
// the local side now, what is on the remote side now, and what both looked like
// when they were last in sync.
//
// The baseline is what makes "deleted" distinguishable from "never existed
// here". Without it, a file present on one side is ambiguous between an
// addition and a deletion, and guessing destroys data. The cases below are
// exhaustive by construction: every combination of (local present, remote
// present, baseline present) is handled.
func classify(l, r *core.Entry, b *core.BaselineEntry, tol int64) (core.Status, string) {
	switch {
	case l == nil && r == nil:
		// Only the baseline has it: deleted on both sides independently.
		// Nothing to do, and the stale row should be pruned.
		return core.StatusSame, "deleted on both sides"

	case b == nil:
		return classifyFirstSight(l, r, tol)

	case l != nil && r != nil:
		return classifyBothPresent(l, r, b, tol)

	case l != nil:
		// Remote is gone. Whether that is safe to propagate depends on whether
		// the local copy was edited in the meantime.
		if changedSince(l, b.LocalSize, b.LocalMTimeNS, tol) {
			return core.StatusConflictDeleteModify,
				"deleted on the remote side but modified locally"
		}
		return core.StatusDeletedRemote, "deleted on the remote side"

	default:
		if changedSince(r, b.RemoteSize, b.RemoteMTimeNS, tol) {
			return core.StatusConflictDeleteModify,
				"deleted locally but modified on the remote side"
		}
		return core.StatusDeletedLocal, "deleted locally"
	}
}

// classifyFirstSight handles a path with no baseline row.
//
// Nothing here may ever infer a deletion: with no record of a previous sync,
// a one-sided file is an addition. This is the rule that makes a first run
// safe on an existing library.
func classifyFirstSight(l, r *core.Entry, tol int64) (core.Status, string) {
	switch {
	case l != nil && r != nil:
		if l.Kind != r.Kind {
			return core.StatusTypeConflict, "different kinds on each side"
		}
		if l.Kind != core.KindFile || sameFile(l, r, tol) {
			return core.StatusSame, ""
		}
		// Present on both sides, different, and no common ancestor to say
		// which one moved. The user has to choose.
		return core.StatusConflictModified, "differs on both sides, and was never recorded as in sync, so there is nothing to say which side changed"
	case l != nil:
		return core.StatusNewLocal, ""
	default:
		return core.StatusNewRemote, ""
	}
}

// classifyBothPresent handles a path present on both sides with a baseline.
func classifyBothPresent(l, r *core.Entry, b *core.BaselineEntry, tol int64) (core.Status, string) {
	if l.Kind != r.Kind {
		return core.StatusTypeConflict, "different kinds on each side"
	}
	if l.Kind != core.KindFile {
		return core.StatusSame, ""
	}

	changedL := changedSince(l, b.LocalSize, b.LocalMTimeNS, tol)
	changedR := changedSince(r, b.RemoteSize, b.RemoteMTimeNS, tol)

	switch {
	case changedL && changedR:
		// Both moved. If they happen to have landed on the same content the
		// conflict resolved itself; otherwise it is a real one.
		if sameFile(l, r, tol) {
			return core.StatusSame, "changed on both sides to the same content"
		}
		return core.StatusConflictModified, "changed on both sides since the last sync"
	case changedL:
		return core.StatusModifiedLocal, ""
	case changedR:
		return core.StatusModifiedRemote, ""
	default:
		// Neither changed against the baseline. If they nonetheless differ, the
		// baseline is stale or was adopted over mismatched sides; say so rather
		// than silently reporting "same".
		if !sameFile(l, r, tol) {
			return core.StatusConflictModified, "sides differ but neither matches the baseline"
		}
		return core.StatusSame, ""
	}
}

// changedSince compares an entry against the size and mtime recorded in the
// baseline.
func changedSince(e *core.Entry, size, mtimeNS, tol int64) bool {
	if e.Kind != core.KindFile {
		return false
	}
	if e.Size != size {
		return true
	}
	return absDelta(e.MTimeNS, mtimeNS) > tol
}

// sameFile compares two live entries.
func sameFile(l, r *core.Entry, tol int64) bool {
	return l.Size == r.Size && absDelta(l.MTimeNS, r.MTimeNS) <= tol
}

func absDelta(a, b int64) int64 {
	if d := a - b; d < 0 {
		return -d
	} else {
		return d
	}
}

// actionFor maps a status to the action a plan would take.
//
// Deletion propagation is opt-in per mapping. With it off, a deletion is
// reported but never acted on, which is the safe default for a first-time user
// pointing this at a library they care about.
func actionFor(status core.Status, propagateDeletes bool) core.Action {
	switch status {
	case core.StatusNewLocal, core.StatusModifiedLocal:
		return core.ActionCopyToRemote
	case core.StatusNewRemote, core.StatusModifiedRemote:
		return core.ActionCopyToLocal
	case core.StatusDeletedLocal:
		if propagateDeletes {
			return core.ActionDeleteRemote
		}
		return core.ActionNone
	case core.StatusDeletedRemote:
		if propagateDeletes {
			return core.ActionDeleteLocal
		}
		return core.ActionNone
	case core.StatusConflictModified, core.StatusConflictDeleteModify,
		core.StatusTypeConflict, core.StatusCollision, core.StatusModified:
		return core.ActionConflict
	default:
		return core.ActionNone
	}
}

// applyResolution overrides the default action with a stored user choice.
//
// A resolution is only honored while the state it was decided against still
// holds; core.ResolutionRecord.Valid enforces that. A stale choice silently
// overwriting newer data is exactly the failure this guards against.
func applyResolution(row *core.Diff, res core.Resolution) {
	switch res {
	case core.ResolvePreferLocal:
		if row.Local == nil {
			row.Action = core.ActionDeleteRemote
		} else {
			row.Action = core.ActionCopyToRemote
		}
	case core.ResolvePreferRemote:
		if row.Remote == nil {
			row.Action = core.ActionDeleteLocal
		} else {
			row.Action = core.ActionCopyToLocal
		}
	case core.ResolveSkip:
		row.Action = core.ActionNone
	default:
		return
	}
	row.Resolved = true
}
