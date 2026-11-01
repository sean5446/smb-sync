// Package diff classifies two scans into a comparison and turns that into an
// ordered plan.
//
// With no baseline it uses first-run semantics: a one-sided file is an
// addition and never a deletion. With a baseline it can tell the two apart,
// which is the whole reason the baseline exists.
package diff

import (
	"sort"
	"strings"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/match"
	"github.com/sean5446/smb-sync/internal/scan"
)

// DefaultTolerance absorbs timestamp granularity differences between
// filesystems: FAT stores 2-second resolution, NTFS and SMB 100ns, ext4
// nanoseconds. Without it, the same file compares as modified forever.
const DefaultTolerance = 2 * time.Second

type Options struct {
	Tolerance time.Duration
	// IncludeSame keeps unchanged rows in the output. Off by default: on this
	// library the unchanged rows are almost all of them.
	IncludeSame bool

	// Baseline is what both sides looked like at the last successful sync,
	// scoped to the same subtree as the scans. A nil baseline means first-run
	// semantics.
	//
	// The scope must match: comparing a scan of one folder against the whole
	// baseline would see every path outside that folder as missing from both
	// sides and classify the rest of the library as deleted.
	Baseline map[string]core.BaselineEntry

	// Resolutions are stored user choices, applied only while still valid for
	// the current state of both sides.
	Resolutions map[string]core.ResolutionRecord

	// PropagateDeletes turns a detected deletion into a delete action. Off by
	// default, per mapping.
	PropagateDeletes bool
}

func (o Options) tolerance() time.Duration {
	if o.Tolerance > 0 {
		return o.Tolerance
	}
	return DefaultTolerance
}

// Summary counts rows by status.
type Summary struct {
	Same                 int `json:"same"`
	NewLocal             int `json:"new_local"`
	NewRemote            int `json:"new_remote"`
	Modified             int `json:"modified"`
	ModifiedLocal        int `json:"modified_local"`
	ModifiedRemote       int `json:"modified_remote"`
	DeletedLocal         int `json:"deleted_local"`
	DeletedRemote        int `json:"deleted_remote"`
	ConflictModified     int `json:"conflict_modified"`
	ConflictDeleteModify int `json:"conflict_delete_modify"`
	TypeConflict         int `json:"type_conflict"`
	Collision            int `json:"collision"`
	Total                int `json:"total"`
}

// Conflicts counts rows a plan will refuse to act on.
func (s Summary) Conflicts() int {
	return s.ConflictModified + s.ConflictDeleteModify + s.TypeConflict +
		s.Collision + s.Modified
}

type Result struct {
	Rows    []core.Diff `json:"rows"`
	Summary Summary     `json:"summary"`
	// Differences is true when anything other than "same" was found. It drives
	// the distinct exit code for `diff --check`.
	Differences bool `json:"differences"`
	// HasBaseline records whether deletions could be detected at all, so output
	// can say "first run" rather than implying deletions were ruled out.
	HasBaseline bool `json:"has_baseline"`
	// Stale are baseline paths now absent from both sides: deleted
	// independently on each. They are pruned when the baseline is next written.
	Stale []string `json:"stale,omitempty"`
}

// Compare classifies a local and a remote scan.
func Compare(local, remote *scan.Result, opts Options) *Result {
	tol := int64(opts.tolerance())

	byLocal := indexEntries(local.Entries)
	byRemote := indexEntries(remote.Entries)

	keys := make(map[string]struct{}, len(byLocal)+len(byRemote)+len(opts.Baseline))
	for k := range byLocal {
		keys[k] = struct{}{}
	}
	for k := range byRemote {
		keys[k] = struct{}{}
	}
	// Baseline keys matter even when both sides lack them: that combination is
	// precisely a path deleted on both sides, which would otherwise be
	// invisible and linger in the baseline forever.
	for k := range opts.Baseline {
		keys[k] = struct{}{}
	}

	out := &Result{HasBaseline: opts.Baseline != nil}

	for k := range keys {
		l := lookup(byLocal, k)
		r := lookup(byRemote, k)

		var b *core.BaselineEntry
		if opts.Baseline != nil {
			if be, ok := opts.Baseline[k]; ok {
				b = &be
			}
		}

		if l == nil && r == nil {
			out.Stale = append(out.Stale, k)
			continue
		}

		status, note := classify(l, r, b, tol)
		row := core.Diff{
			MatchKey: k,
			Path:     displayPath(l, r, b),
			Status:   status,
			Action:   actionFor(status, opts.PropagateDeletes),
			Local:    l,
			Remote:   r,
			Note:     note,
		}

		if res, ok := opts.Resolutions[k]; ok && res.Valid(l, r, tol) {
			applyResolution(&row, res.Resolution)
		}

		if l != nil && r != nil && l.DisplayPath != r.DisplayPath {
			// Same file, different spelling: a case-only or normalization-only
			// difference the fold policy matched.
			row.Note = appendNote(row.Note,
				"name differs: "+l.DisplayPath+" vs "+r.DisplayPath)
		}

		out.Rows = append(out.Rows, row)
	}

	// Collisions are reported on whichever side produced them. Neither side can
	// be synced for that key, so they get their own status rather than being
	// quietly omitted.
	for _, c := range append(append([]match.Collision{}, local.Collisions...), remote.Collisions...) {
		out.Rows = append(out.Rows, core.Diff{
			MatchKey: c.MatchKey,
			Path:     c.Paths[0],
			Status:   core.StatusCollision,
			Action:   core.ActionConflict,
			Note:     "paths differing only by case or normalization: " + strings.Join(c.Paths, ", "),
		})
	}

	sort.Slice(out.Rows, func(i, j int) bool {
		if out.Rows[i].Path != out.Rows[j].Path {
			return out.Rows[i].Path < out.Rows[j].Path
		}
		return out.Rows[i].MatchKey < out.Rows[j].MatchKey
	})
	sort.Strings(out.Stale)

	filtered := out.Rows[:0]
	for _, row := range out.Rows {
		count(&out.Summary, row.Status)
		if row.Status != core.StatusSame {
			out.Differences = true
		}
		if row.Status == core.StatusSame && !opts.IncludeSame {
			continue
		}
		filtered = append(filtered, row)
	}
	out.Rows = filtered
	return out
}

// displayPath prefers a live side's spelling, falling back to the baseline's
// for a path that no longer exists anywhere.
func displayPath(l, r *core.Entry, b *core.BaselineEntry) string {
	switch {
	case l != nil:
		return l.DisplayPath
	case r != nil:
		return r.DisplayPath
	case b != nil && b.LocalDisplayPath != "":
		return b.LocalDisplayPath
	case b != nil:
		return b.RemoteDisplayPath
	default:
		return ""
	}
}

func appendNote(existing, add string) string {
	if existing == "" {
		return add
	}
	return existing + "; " + add
}

func lookup(m map[string]core.Entry, k string) *core.Entry {
	if e, ok := m[k]; ok {
		return &e
	}
	return nil
}

func count(s *Summary, st core.Status) {
	s.Total++
	switch st {
	case core.StatusSame:
		s.Same++
	case core.StatusNewLocal:
		s.NewLocal++
	case core.StatusNewRemote:
		s.NewRemote++
	case core.StatusModified:
		s.Modified++
	case core.StatusModifiedLocal:
		s.ModifiedLocal++
	case core.StatusModifiedRemote:
		s.ModifiedRemote++
	case core.StatusDeletedLocal:
		s.DeletedLocal++
	case core.StatusDeletedRemote:
		s.DeletedRemote++
	case core.StatusConflictModified:
		s.ConflictModified++
	case core.StatusConflictDeleteModify:
		s.ConflictDeleteModify++
	case core.StatusTypeConflict:
		s.TypeConflict++
	case core.StatusCollision:
		s.Collision++
	}
}

func indexEntries(entries []core.Entry) map[string]core.Entry {
	m := make(map[string]core.Entry, len(entries))
	for _, e := range entries {
		m[e.MatchKey] = e
	}
	return m
}
