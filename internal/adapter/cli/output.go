package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sean5446/smb-sync/internal/app"
	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/diff"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/scan"
	"github.com/sean5446/smb-sync/internal/transfer"
)

type Format string

const (
	FormatHuman  Format = "human"
	FormatJSON   Format = "json"
	FormatNDJSON Format = "ndjson"
)

func parseFormat(s string) (Format, error) {
	switch Format(s) {
	case FormatHuman, FormatJSON, FormatNDJSON:
		return Format(s), nil
	default:
		return "", fmt.Errorf("unknown output format %q (want human, json, or ndjson)", s)
	}
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// humanBytes formats a size for people, not for parsing. The numeric value is
// always available in JSON output.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 5; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func printScanHuman(w io.Writer, sr *scan.Result, label string) {
	fmt.Fprintf(w, "%s %s\n", label, sr.Source)
	fmt.Fprintf(w, "  %d files, %d dirs, %s, in %s\n",
		sr.Files, sr.Dirs, humanBytes(sr.Bytes), sr.Duration.Round(time.Millisecond))
	if len(sr.Collisions) > 0 {
		fmt.Fprintf(w, "  %d name collisions (not synced):\n", len(sr.Collisions))
		for _, c := range sr.Collisions {
			fmt.Fprintf(w, "    %s\n", strings.Join(c.Paths, " <-> "))
		}
	}
	if len(sr.Skipped) > 0 {
		fmt.Fprintf(w, "  %d skipped:\n", len(sr.Skipped))
		for i, s := range sr.Skipped {
			if i == 10 {
				fmt.Fprintf(w, "    ... and %d more\n", len(sr.Skipped)-10)
				break
			}
			fmt.Fprintf(w, "    %s: %s\n", s.Path, s.Reason)
		}
	}
}

var statusLabel = map[core.Status]string{
	core.StatusSame:                 "same",
	core.StatusNewLocal:             "new local",
	core.StatusNewRemote:            "new remote",
	core.StatusModified:             "modified",
	core.StatusModifiedLocal:        "modified local",
	core.StatusModifiedRemote:       "modified remote",
	core.StatusDeletedLocal:         "deleted local",
	core.StatusDeletedRemote:        "deleted remote",
	core.StatusConflictModified:     "CONFLICT both",
	core.StatusConflictDeleteModify: "CONFLICT del/edit",
	core.StatusTypeConflict:         "type conflict",
	core.StatusCollision:            "collision",
}

// labelFor never returns an empty cell. A status with no label would render as
// a blank column, which reads as "nothing to see here" for precisely the rows
// that need attention.
func labelFor(s core.Status) string {
	if l, ok := statusLabel[s]; ok {
		return l
	}
	return string(s)
}

func printDiffHuman(w io.Writer, res *diff.Result) {
	if len(res.Rows) == 0 {
		fmt.Fprintln(w, "No differences.")
		return
	}
	// Path goes last. It is the only unbounded-width column, and putting it in
	// the middle makes tabwriter pad every other column out to the longest path.
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATUS\tLOCAL\tREMOTE\tPATH")
	for _, row := range res.Rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n",
			labelFor(row.Status), sideCell(row.Local), sideCell(row.Remote), row.Path)
	}
	tw.Flush()

	printSummary(w, res)

	for _, row := range res.Rows {
		if row.Note != "" {
			fmt.Fprintf(w, "note: %s: %s\n", row.Path, row.Note)
		}
	}
}

func sideCell(e *core.Entry) string {
	if e == nil {
		return "-"
	}
	if e.Kind == core.KindDir {
		return "<dir>"
	}
	return fmt.Sprintf("%s  %s", humanBytes(e.Size), e.ModTime().Format("2006-01-02 15:04"))
}

// progressSink renders scan progress to stderr, leaving stdout clean for data.
//
// It is throttled: a scan of this library emits an event per entry, and
// rendering each one would cost more than the scan.
type progressSink struct {
	w        io.Writer
	isTTY    bool
	lastLine int
}

func newProgressSink() events.Sink {
	isTTY := isTerminal(os.Stderr)
	p := &progressSink{w: os.Stderr, isTTY: isTTY}
	// 4 per second, matching the event contract in PLAN.md.
	return events.NewThrottle(p, 250*time.Millisecond)
}

func (p *progressSink) Emit(e events.Event) {
	switch e.Type {
	case events.ScanProgress:
		if !p.isTTY {
			return
		}
		line := fmt.Sprintf("  %-6s scanning %d files, %d dirs", e.Side, e.FilesDone, e.DirsDone)
		fmt.Fprintf(p.w, "\r%-*s", p.lastLine, line)
		p.lastLine = len(line)
	case events.ScanDone:
		if p.isTTY && p.lastLine > 0 {
			fmt.Fprintf(p.w, "\r%*s\r", p.lastLine, "")
			p.lastLine = 0
		}
	case events.ScanError:
		if p.isTTY && p.lastLine > 0 {
			fmt.Fprintf(p.w, "\r%*s\r", p.lastLine, "")
			p.lastLine = 0
		}
		fmt.Fprintf(p.w, "error: %s\n", e.Error)
	}
}

// ndjsonSink writes the event contract verbatim, one object per line.
type ndjsonSink struct{ enc *json.Encoder }

func newNDJSONSink(w io.Writer) events.Sink {
	return &ndjsonSink{enc: json.NewEncoder(w)}
}

func (s *ndjsonSink) Emit(e events.Event) { _ = s.enc.Encode(e) }

func sortedStatuses(filter map[core.Status]bool) []string {
	out := make([]string, 0, len(filter))
	for s := range filter {
		out = append(out, string(s))
	}
	sort.Strings(out)
	return out
}

var actionLabel = map[core.Action]string{
	core.ActionCopyToRemote: "copy -> remote",
	core.ActionCopyToLocal:  "copy -> local",
	core.ActionDeleteLocal:  "delete local",
	core.ActionDeleteRemote: "delete remote",
	core.ActionConflict:     "needs you",
	core.ActionNone:         "skip",
}

func printPlanHuman(w io.Writer, p *core.Plan, res *diff.Result) {
	if !p.HasBaseline {
		// Say this plainly. A plan built without a baseline is not wrong, but it
		// cannot contain a deletion, and a user who expects deletions to
		// propagate needs to know why none appeared.
		fmt.Fprintln(w, "No baseline for this mapping yet, so one-sided files are treated as")
		fmt.Fprintln(w, "additions and deletions cannot be detected.")
		fmt.Fprintln(w)
	}

	if p.Summary.Operations() == 0 && p.Summary.Blocked == 0 {
		fmt.Fprintln(w, "Nothing to do.")
		return
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SEQ\tACTION\tSIZE\tPATH")
	for _, a := range p.Actions {
		if a.Status == core.ActionBlocked {
			continue
		}
		size := "-"
		if a.BytesTotal > 0 {
			size = humanBytes(a.BytesTotal)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", a.Seq, actionLabel[a.Action], size, a.DisplayPath)
	}
	tw.Flush()

	s := p.Summary
	fmt.Fprintf(w, "\nPlan %s: %d operations, %s to copy\n",
		p.ID, s.Operations(), humanBytes(s.BytesToCopy))
	fmt.Fprintf(w, "  %d to remote, %d to local, %s\n",
		s.CopyToRemote, s.CopyToLocal,
		plural(s.DeleteLocal+s.DeleteRemote, "deletion", "deletions"))

	if s.Blocked > 0 {
		fmt.Fprintf(w, "\n%s a decision and %s in the plan:\n",
			plural(s.Blocked, "path needs", "paths need"),
			pick(s.Blocked, "is not", "are not"))
		shown := 0
		for _, a := range p.Actions {
			if a.Status != core.ActionBlocked {
				continue
			}
			if shown == 10 {
				fmt.Fprintf(w, "  ... and %d more\n", s.Blocked-shown)
				break
			}
			fmt.Fprintf(w, "  %s  (%s)\n", a.DisplayPath, a.Reason)
			shown++
		}
		fmt.Fprintln(w, "\nResolve one with: syncctl conflicts set --mapping N --path P --resolution prefer_local")
	}

	if res != nil && len(res.Stale) > 0 {
		fmt.Fprintf(w, "\n%s gone from both sides and will be pruned.\n",
			plural(len(res.Stale), "baseline path is", "baseline paths are"))
	}

	fmt.Fprintln(w, "\nNothing has been changed. Apply it with: syncctl sync --mapping N --apply")
}

// printSummary reports every non-zero bucket.
//
// It is built from the counters rather than a fixed sentence so a status added
// later cannot silently vanish from the output, which is how the directional
// and deletion states went unreported when the baseline landed.
func printSummary(w io.Writer, res *diff.Result) {
	s := res.Summary
	buckets := []struct {
		n     int
		label string
	}{
		{s.NewLocal, "new local"},
		{s.NewRemote, "new remote"},
		{s.ModifiedLocal, "modified local"},
		{s.ModifiedRemote, "modified remote"},
		{s.DeletedLocal, "deleted local"},
		{s.DeletedRemote, "deleted remote"},
		{s.Modified, "modified (no baseline)"},
		{s.ConflictModified, "conflicting (both changed)"},
		{s.ConflictDeleteModify, "conflicting (deleted vs edited)"},
		{s.TypeConflict, "type conflicts"},
		{s.Collision, "name collisions"},
	}

	var parts []string
	for _, b := range buckets {
		if b.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", b.n, b.label))
		}
	}

	fmt.Fprintf(w, "\n%s", plural(s.Total-s.Same, "difference", "differences"))
	if len(parts) > 0 {
		fmt.Fprintf(w, ": %s", strings.Join(parts, ", "))
	}
	fmt.Fprintf(w, " (%d same)\n", s.Same)

	if !res.HasBaseline {
		fmt.Fprintln(w, "\nNo baseline yet: one-sided files are treated as additions and")
		fmt.Fprintln(w, "deletions cannot be detected. If both sides are already aligned, run")
		fmt.Fprintln(w, "  syncctl baseline adopt --mapping N")
	}
	if n := s.Conflicts(); n > 0 {
		fmt.Fprintf(w, "\n%s need a decision; resolve with:\n", plural(n, "path", "paths"))
		fmt.Fprintln(w, "  syncctl conflicts set --mapping N --path P --resolution prefer_local")
	}
	if len(res.Stale) > 0 {
		fmt.Fprintf(w, "\n%s gone from both sides and will be pruned.\n",
			plural(len(res.Stale), "baseline path is", "baseline paths are"))
	}
}

// plural picks the right noun form, because "1 paths need a decision" reads
// like a bug in output nobody has proofread.
func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// pick chooses a form without printing the count, for the second half of a
// sentence that has already said how many.
func pick(n int, singular, plural string) string {
	if n == 1 {
		return singular
	}
	return plural
}

func printRecoveryHuman(w io.Writer, rep *transfer.RecoveryReport) {
	if rep == nil || rep.Empty() {
		return
	}
	fmt.Fprintf(w, "Recovered %s from an interrupted run:\n",
		plural(len(rep.Outcomes)+len(rep.Quarantined), "operation", "operations"))
	for _, o := range rep.Outcomes {
		fmt.Fprintf(w, "  %s: %s (%s)\n", o.Path, o.Action, o.Detail)
	}
	for _, o := range rep.Quarantined {
		// These need a human. Make them impossible to skim past.
		fmt.Fprintf(w, "  NEEDS ATTENTION  %s: %s\n", o.Path, o.Detail)
	}
	fmt.Fprintln(w)
}

func printApplyHuman(w io.Writer, res *app.SyncResult) {
	rep := res.Report
	if rep == nil {
		return
	}
	// A dry run reports in the conditional. Saying "1 file copied" directly
	// under "nothing was changed" is a contradiction the reader has to resolve
	// every time, and the counts are the part people skim.
	verb := []string{"copied", "deleted", "created"}
	if rep.DryRun {
		fmt.Fprintln(w, "Dry run: nothing was changed. This is what would happen.")
		verb = []string{"to copy", "to delete", "to create"}
	}

	fmt.Fprintf(w, "%s %s, %s %s, %s %s",
		plural(rep.Copied, "file", "files"), verb[0],
		plural(rep.Deleted, "file", "files"), verb[1],
		plural(rep.Created, "directory", "directories"), verb[2])
	if rep.Bytes > 0 {
		secs := rep.Duration.Seconds()
		rate := ""
		if secs > 0.5 {
			rate = fmt.Sprintf(" at %s/s", humanBytes(int64(float64(rep.Bytes)/secs)))
		}
		fmt.Fprintf(w, ", %s%s", humanBytes(rep.Bytes), rate)
	}
	fmt.Fprintf(w, ", in %s\n", rep.Duration.Round(time.Millisecond))

	if rep.Skipped > 0 {
		if rep.Skipped == 1 {
			fmt.Fprintln(w, "1 path was skipped because it needs a decision.")
		} else {
			fmt.Fprintf(w, "%d paths were skipped because they need a decision.\n", rep.Skipped)
		}
	}
	if rep.Failed > 0 {
		fmt.Fprintf(w, "\n%s failed:\n", plural(rep.Failed, "operation", "operations"))
		for i, f := range rep.Failures {
			if i == 10 {
				fmt.Fprintf(w, "  ... and %d more\n", len(rep.Failures)-10)
				break
			}
			fmt.Fprintf(w, "  %s (%s): %s\n", f.Path, f.Action, f.Error)
		}
	}
	if !rep.DryRun && rep.Deleted > 0 {
		fmt.Fprintf(w, "\nDeleted files are in %s/%s and can be restored with: syncctl undo --id N\n",
			transfer.TrashDir, rep.JobID)
	}
}

// printSelectionHuman reports what a narrowed run could not honour.
//
// Silence here would be the worst outcome: a user who picked six files and got
// four needs to be told which two, and why, rather than counting rows.
func printSelectionHuman(w io.Writer, rep *diff.SelectionReport) {
	if rep == nil || rep.Clean() {
		return
	}
	if len(rep.Missing) > 0 {
		fmt.Fprintf(w, "\n%s no longer needed syncing, so %s skipped:\n",
			plural(len(rep.Missing), "path", "paths"),
			pick(len(rep.Missing), "it was", "they were"))
		for _, k := range rep.Missing {
			fmt.Fprintf(w, "  %s\n", k)
		}
	}
	if len(rep.Mismatched) > 0 {
		fmt.Fprintf(w, "\n%s changed since you chose, so %s skipped:\n",
			plural(len(rep.Mismatched), "path has", "paths have"),
			pick(len(rep.Mismatched), "it was", "they were"))
		for _, m := range rep.Mismatched {
			fmt.Fprintf(w, "  %s  (you chose %s, now %s)\n",
				m.Path, actionLabel[m.Wanted], actionLabel[m.Now])
		}
	}
}
