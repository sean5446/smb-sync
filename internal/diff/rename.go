package diff

import (
	"github.com/sean5446/smb-sync/internal/core"
)

// RenameOptions tunes move detection.
type RenameOptions struct {
	// MinSize is the floor below which pairing is not attempted. Small files
	// are cheap to re-copy and are where false pairs cluster, because many of
	// them share a size and a timestamp.
	MinSize int64
	// Enabled turns detection on. Off means every move is a delete plus a copy.
	Enabled bool
}

func DefaultRenameOptions() RenameOptions {
	return RenameOptions{MinSize: 1 << 20, Enabled: true}
}

// renameCandidate is one side of a potential move.
type renameCandidate struct {
	idx   int
	entry *core.Entry
}

// DetectRenames pairs deletions with additions that are the same file moved.
//
// Without this, reorganising a folder re-sends its contents: for a large media
// library that is the difference between a rename and an overnight upload.
//
// The pairing is deliberately conservative, because a wrong pair silently moves
// a file somewhere the user did not ask for:
//
//   - Both halves must be on the same side of the same mapping.
//   - Size and mtime must match EXACTLY. The 1-2 second tolerance used for
//     change detection would pair unrelated files here.
//   - Files below MinSize are never paired.
//   - A deletion with more than one candidate partner pairs with none of them.
//   - Where both carry a stable file identity, it must agree. An identity
//     mismatch vetoes a pair that size and mtime would otherwise accept.
//
// Every detected rename is marked for confirmation. Nothing here applies
// automatically.
func DetectRenames(res *Result, opts RenameOptions) int {
	if !opts.Enabled {
		return 0
	}

	// Group by side. A move is a deletion and an addition on the SAME side:
	// the file left one place and appeared in another on that side.
	localAdds, localDels := candidates(res, core.StatusNewLocal, core.StatusDeletedLocal)
	remoteAdds, remoteDels := candidates(res, core.StatusNewRemote, core.StatusDeletedRemote)

	n := pair(res, localDels, localAdds, opts, core.ActionRenameRemote)
	n += pair(res, remoteDels, remoteAdds, opts, core.ActionRenameLocal)
	return n
}

func candidates(res *Result, addStatus, delStatus core.Status) (adds, dels []renameCandidate) {
	for i := range res.Rows {
		row := &res.Rows[i]
		switch row.Status {
		case addStatus:
			if e := liveEntry(row); e != nil && e.Kind == core.KindFile {
				adds = append(adds, renameCandidate{idx: i, entry: e})
			}
		case delStatus:
			if e := liveEntry(row); e != nil && e.Kind == core.KindFile {
				dels = append(dels, renameCandidate{idx: i, entry: e})
			}
		}
	}
	return adds, dels
}

// liveEntry returns whichever side still has the file.
func liveEntry(row *core.Diff) *core.Entry {
	if row.Local != nil {
		return row.Local
	}
	return row.Remote
}

func pair(res *Result, dels, adds []renameCandidate, opts RenameOptions, action core.Action) int {
	used := make(map[int]bool, len(adds))
	found := 0

	for _, d := range dels {
		if d.entry.Size < opts.MinSize {
			continue
		}

		var match *renameCandidate
		ambiguous := false
		for i := range adds {
			a := &adds[i]
			if used[a.idx] || a.entry.Size < opts.MinSize {
				continue
			}
			if !sameContent(d.entry, a.entry) {
				continue
			}
			if match != nil {
				// More than one plausible partner: pair none of them rather
				// than picking arbitrarily.
				ambiguous = true
				break
			}
			match = a
		}
		if ambiguous || match == nil {
			continue
		}

		used[match.idx] = true
		found++

		// The addition becomes the rename; the deletion is absorbed into it.
		add := &res.Rows[match.idx]
		del := &res.Rows[d.idx]

		add.Status = core.StatusRenamed
		add.Action = action
		add.RenameFrom = del.Path
		add.Note = appendNote(add.Note, "looks like a move from "+del.Path+"; confirm before applying")

		del.Status = core.StatusRenamed
		del.Action = core.ActionNone
		del.Note = appendNote(del.Note, "paired as a move to "+add.Path)
		del.AbsorbedBy = add.MatchKey
	}
	return found
}

// sameContent decides whether two entries are plausibly the same bytes.
//
// Exact size and exact mtime, not the comparison tolerance: a tolerance here
// would pair files that merely happen to be similar.
func sameContent(a, b *core.Entry) bool {
	if a.Size != b.Size || a.MTimeNS != b.MTimeNS {
		return false
	}
	// Where both sides supply a stable identity, it is authoritative in both
	// directions: it can confirm a pair, and a mismatch vetoes one that size
	// and time would have accepted.
	if a.FileID != 0 && b.FileID != 0 && a.FileID != b.FileID {
		return false
	}
	return true
}
