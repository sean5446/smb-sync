package core

// ActionStatus is the per-action state within a plan.
type ActionStatus string

const (
	ActionPending ActionStatus = "pending"
	// ActionBlocked is a row the plan deliberately refuses to act on. Blocked
	// rows are kept rather than dropped, so a plan shows what it would not
	// decide instead of silently narrowing.
	ActionBlocked ActionStatus = "blocked"
)

type PlanAction struct {
	Seq         int          `json:"seq"`
	MatchKey    string       `json:"match_key"`
	DisplayPath string       `json:"display_path"`
	Action      Action       `json:"action"`
	Kind        Kind         `json:"kind"`
	Status      ActionStatus `json:"status"`
	BytesTotal  int64        `json:"bytes_total"`
	Reason      string       `json:"reason,omitempty"`
}

type PlanSummary struct {
	CopyToRemote int   `json:"copy_to_remote"`
	CopyToLocal  int   `json:"copy_to_local"`
	DeleteLocal  int   `json:"delete_local"`
	DeleteRemote int   `json:"delete_remote"`
	Blocked      int   `json:"blocked"`
	BytesToCopy  int64 `json:"bytes_to_copy"`
}

func (s PlanSummary) Operations() int {
	return s.CopyToRemote + s.CopyToLocal + s.DeleteLocal + s.DeleteRemote
}

type Plan struct {
	ID        string       `json:"id"`
	MappingID int          `json:"mapping_id"`
	Subpath   string       `json:"subpath,omitempty"`
	CreatedAt int64        `json:"created_at"`
	Actions   []PlanAction `json:"actions"`
	Summary   PlanSummary  `json:"summary"`
	// HasBaseline records whether deletions were detectable when this plan was
	// built, so applying it later can tell the difference.
	HasBaseline bool `json:"has_baseline"`
}

// SelectedAction is one entry a user picked out of a plan they were shown.
//
// Action records what they were told would happen. It is carried so that a
// selection made against one comparison can be checked against the plan that
// is actually about to run: if the file changed in between and the proposed
// action is no longer the same, the selection is reported and dropped rather
// than applied to something the user never agreed to. An empty Action means
// "whatever the plan says", which is what a path given on the command line
// means.
type SelectedAction struct {
	MatchKey string `json:"match_key"`
	Action   Action `json:"action,omitempty"`
	// Display is the path as the user wrote or saw it. Reports quote this back
	// rather than the folded key, because being told that "movies/onlyb.mkv"
	// was skipped when you asked for "Movies/onlyB.mkv" reads like a different
	// file.
	Display string `json:"display,omitempty"`
}

// Label returns the best name to show for a selection.
func (s SelectedAction) Label() string {
	if s.Display != "" {
		return s.Display
	}
	return s.MatchKey
}
