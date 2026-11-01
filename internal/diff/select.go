package diff

import (
	"strings"

	"github.com/sean5446/smb-sync/internal/core"
)

// Mismatch is a selected path whose proposed action has changed since the user
// chose it.
type Mismatch struct {
	MatchKey string      `json:"match_key"`
	Path     string      `json:"path"`
	Wanted   core.Action `json:"wanted"`
	Now      core.Action `json:"now"`
}

// SelectionReport says what a selection resolved to against a fresh plan.
//
// Every field here exists to be shown. A subset apply that silently did
// something other than what was asked would be worse than one that refused, so
// the three ways a selection can fail to mean what it meant are all reported
// rather than absorbed.
type SelectionReport struct {
	Requested int `json:"requested"`
	Applied   int `json:"applied"`
	// Missing are selected paths with no action in the current plan: the
	// difference went away, usually because something else already handled it.
	Missing []string `json:"missing,omitempty"`
	// Mismatched are selected paths the plan now wants to treat differently.
	// They are never applied.
	Mismatched []Mismatch `json:"mismatched,omitempty"`
	// Implied are directories added because a selected file had nowhere to
	// land without them.
	Implied []string `json:"implied,omitempty"`
}

func (r *SelectionReport) Clean() bool {
	return r == nil || (len(r.Missing) == 0 && len(r.Mismatched) == 0)
}

// SelectPlan narrows a plan to the actions a user picked.
//
// Directory creations that a selected copy depends on are pulled in
// automatically: selecting a file but not the folder it goes in is not a
// meaningful choice, it is a way to make the copy fail.
//
// Blocked rows are kept. They are never executed, and dropping them would make
// a filtered plan look like it had decided things it had refused to decide.
func SelectPlan(p *core.Plan, sel []core.SelectedAction) (*core.Plan, *SelectionReport) {
	rep := &SelectionReport{Requested: len(sel)}

	byKey := make(map[string]core.PlanAction, len(p.Actions))
	for _, a := range p.Actions {
		if a.Status == core.ActionPending {
			byKey[a.MatchKey] = a
		}
	}

	keep := map[string]bool{}
	for _, s := range sel {
		a, ok := byKey[s.MatchKey]
		if !ok {
			rep.Missing = append(rep.Missing, s.Label())
			continue
		}
		if s.Action != "" && s.Action != a.Action {
			rep.Mismatched = append(rep.Mismatched, Mismatch{
				MatchKey: s.MatchKey, Path: a.DisplayPath,
				Wanted: s.Action, Now: a.Action,
			})
			continue
		}
		keep[s.MatchKey] = true
	}

	// Pull in the directories a kept copy needs. This runs over the kept set
	// rather than the selection, so a directory implied by one file is not
	// counted twice when a sibling needs it too.
	for key := range keep {
		a := byKey[key]
		if a.Kind == core.KindDir {
			continue
		}
		for dirKey, dirAction := range byKey {
			if dirAction.Kind != core.KindDir || dirAction.Action != a.Action {
				continue
			}
			if keep[dirKey] || !strings.HasPrefix(key, dirKey+"/") {
				continue
			}
			keep[dirKey] = true
			rep.Implied = append(rep.Implied, dirAction.DisplayPath)
		}
	}

	out := &core.Plan{
		ID:          newPlanID(),
		MappingID:   p.MappingID,
		Subpath:     p.Subpath,
		CreatedAt:   p.CreatedAt,
		HasBaseline: p.HasBaseline,
	}
	for _, a := range p.Actions {
		if a.Status == core.ActionBlocked || keep[a.MatchKey] {
			out.Actions = append(out.Actions, a)
		}
	}
	orderActions(out.Actions)
	for i := range out.Actions {
		out.Actions[i].Seq = i
	}
	out.Summary = summarize(out.Actions)
	rep.Applied = out.Summary.Operations()
	return out, rep
}

// summarize counts a set of actions.
//
// It is shared by BuildPlan and SelectPlan so that a filtered plan's numbers
// are produced by the same code as an unfiltered one's; two implementations
// would eventually disagree, and the summary is what the user approves.
func summarize(actions []core.PlanAction) core.PlanSummary {
	var s core.PlanSummary
	for _, a := range actions {
		if a.Status == core.ActionBlocked {
			s.Blocked++
			continue
		}
		switch a.Action {
		case core.ActionCopyToRemote:
			s.CopyToRemote++
			s.BytesToCopy += a.BytesTotal
		case core.ActionCopyToLocal:
			s.CopyToLocal++
			s.BytesToCopy += a.BytesTotal
		case core.ActionDeleteLocal:
			s.DeleteLocal++
		case core.ActionDeleteRemote:
			s.DeleteRemote++
		}
	}
	return s
}
