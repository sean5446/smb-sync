package diff

import (
	"crypto/rand"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
)

// BuildPlan turns a comparison into an ordered list of operations.
//
// A plan is an ordered list, not a set. Order matters for correctness, not
// tidiness: a file cannot be copied into a directory that does not exist yet,
// and a directory cannot be removed before its contents.
func BuildPlan(mappingID int, subpath string, res *Result) *core.Plan {
	p := &core.Plan{
		ID:          newPlanID(),
		MappingID:   mappingID,
		Subpath:     subpath,
		CreatedAt:   time.Now().UnixNano(),
		HasBaseline: res.HasBaseline,
	}

	for _, row := range res.Rows {
		if row.Status == core.StatusSame {
			continue
		}
		kind := rowKind(row)

		if row.Action == core.ActionConflict || row.Action == core.ActionNone {
			// Keep it visible. A plan that drops what it could not decide looks
			// complete while quietly leaving differences behind.
			reason := row.Note
			if reason == "" {
				reason = string(row.Status)
			}
			p.Actions = append(p.Actions, core.PlanAction{
				MatchKey: row.MatchKey, DisplayPath: row.Path, Action: row.Action,
				Kind: kind, Status: core.ActionBlocked, Reason: reason,
			})
			continue
		}

		a := core.PlanAction{
			MatchKey: row.MatchKey, DisplayPath: row.Path, Action: row.Action,
			Kind: kind, Status: core.ActionPending,
		}
		if kind == core.KindFile {
			a.BytesTotal = copyBytes(row)
		}
		p.Actions = append(p.Actions, a)
	}

	orderActions(p.Actions)
	for i := range p.Actions {
		p.Actions[i].Seq = i
	}
	p.Summary = summarize(p.Actions)
	return p
}

// orderActions sorts a plan into a safely executable order:
//
//  1. directory creations, parents before children
//  2. file copies
//  3. file deletions
//  4. directory deletions, children before parents
//
// Blocked rows sort last; they are never executed and exist for reporting.
func orderActions(actions []core.PlanAction) {
	sort.SliceStable(actions, func(i, j int) bool {
		gi, gj := actionGroup(actions[i]), actionGroup(actions[j])
		if gi != gj {
			return gi < gj
		}
		di, dj := depth(actions[i].DisplayPath), depth(actions[j].DisplayPath)
		switch gi {
		case groupMkdir:
			// Shallowest first: a parent must exist before its children.
			if di != dj {
				return di < dj
			}
		case groupRmdir:
			// Deepest first: a directory must be empty before it is removed.
			if di != dj {
				return di > dj
			}
		}
		return actions[i].DisplayPath < actions[j].DisplayPath
	})
}

const (
	groupMkdir = iota
	groupCopy
	groupRmFile
	groupRmdir
	groupBlocked
)

func actionGroup(a core.PlanAction) int {
	if a.Status == core.ActionBlocked {
		return groupBlocked
	}
	isDir := a.Kind == core.KindDir
	switch a.Action {
	case core.ActionCopyToLocal, core.ActionCopyToRemote:
		if isDir {
			return groupMkdir
		}
		return groupCopy
	case core.ActionDeleteLocal, core.ActionDeleteRemote:
		if isDir {
			return groupRmdir
		}
		return groupRmFile
	}
	return groupBlocked
}

func depth(p string) int { return strings.Count(p, "/") }

func rowKind(row core.Diff) core.Kind {
	switch {
	case row.Local != nil:
		return row.Local.Kind
	case row.Remote != nil:
		return row.Remote.Kind
	default:
		return core.KindOther
	}
}

// copyBytes is the size of whichever side is the copy source.
func copyBytes(row core.Diff) int64 {
	switch row.Action {
	case core.ActionCopyToRemote:
		if row.Local != nil {
			return row.Local.Size
		}
	case core.ActionCopyToLocal:
		if row.Remote != nil {
			return row.Remote.Size
		}
	}
	return 0
}

func newPlanID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return time.Now().UTC().Format("20060102T150405.000000000")
	}
	return time.Now().UTC().Format("20060102T150405-") + hex.EncodeToString(b[:])
}
