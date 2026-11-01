package httpui

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/sean5446/smb-sync/internal/app"
	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/diff"
	"github.com/sean5446/smb-sync/internal/match"
	"github.com/sean5446/smb-sync/internal/scan"
)

// maxRows caps how many comparison rows one response carries.
//
// A full share produces more rows than a browser can hold, let alone paint.
// The cap is explicit and reported, so the page can say the view is partial
// instead of quietly showing a prefix as if it were everything. Scoping with a
// subpath is the real answer, and the UI says so when this trips.
const maxRows = 5000

// scanView is a scan without its entries.
//
// The entries are the whole point of a scan internally and useless to the page:
// a hundred thousand of them would be tens of megabytes of JSON to render a
// line that says how many there were.
type scanView struct {
	Side       core.Side `json:"side"`
	Source     string    `json:"source"`
	Subpath    string    `json:"subpath,omitempty"`
	Dirs       int64     `json:"dirs"`
	Files      int64     `json:"files"`
	Bytes      int64     `json:"bytes"`
	DurationMS int64     `json:"duration_ms"`
	Collisions int       `json:"collisions"`
	Skipped    int       `json:"skipped"`
}

func viewScan(r *scan.Result) *scanView {
	if r == nil {
		return nil
	}
	return &scanView{
		Side: r.Side, Source: r.Source, Subpath: r.Subpath,
		Dirs: r.Dirs, Files: r.Files, Bytes: r.Bytes,
		DurationMS: r.Duration.Milliseconds(),
		Collisions: len(r.Collisions), Skipped: len(r.Skipped),
	}
}

type diffView struct {
	Rows        []core.Diff  `json:"rows"`
	Total       int          `json:"total"`
	Truncated   bool         `json:"truncated"`
	Summary     diff.Summary `json:"summary"`
	Differences bool         `json:"differences"`
	HasBaseline bool         `json:"has_baseline"`
	Local       *scanView    `json:"local,omitempty"`
	Remote      *scanView    `json:"remote,omitempty"`
}

func viewDiff(sr *app.ScanResult, d *diff.Result) *diffView {
	v := &diffView{
		Total: len(d.Rows), Summary: d.Summary,
		Differences: d.Differences, HasBaseline: d.HasBaseline,
	}
	if len(d.Rows) > maxRows {
		v.Rows, v.Truncated = d.Rows[:maxRows], true
	} else {
		v.Rows = d.Rows
	}
	if v.Rows == nil {
		v.Rows = []core.Diff{}
	}
	if sr != nil {
		v.Local, v.Remote = viewScan(sr.Local), viewScan(sr.Remote)
	}
	return v
}

// runRequest is the body every run endpoint accepts.
type runRequest struct {
	MappingID int    `json:"mapping_id"`
	Subpath   string `json:"subpath"`
	Apply     bool   `json:"apply"`
	Verify    bool   `json:"verify"`
	Renames   bool   `json:"renames"`
	Same      bool   `json:"include_same"`
	// Only narrows a sync to the rows the user ticked. Each entry carries the
	// action that was on screen, so a row that has changed meaning since is
	// reported and skipped rather than applied.
	Only []core.SelectedAction `json:"only"`
}

// start is the shared path for every job-launching endpoint.
//
// The job runs on a context detached from the request, because the request ends
// as soon as the job id is returned and a scan must not die with it. Cancelling
// is explicit, through the job's own endpoint.
func (s *Server) start(w http.ResponseWriter, in runRequest, kind string,
	fn func(ctx context.Context, j *Job, a *app.App) (any, error)) {

	if _, err := s.config().Mapping(in.MappingID); err != nil {
		writeFail(w, err)
		return
	}
	sub := match.CleanUserPath(in.Subpath)

	j, err := s.jobs.Start(context.Background(), kind, in.MappingID, sub,
		func(ctx context.Context, j *Job) (any, error) {
			return fn(ctx, j, s.appForJob(j))
		})
	if err != nil {
		writeFail(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, j.snapshot())
}

func (s *Server) handleRunScan(w http.ResponseWriter, r *http.Request) {
	var in runRequest
	if !decode(w, r, &in) {
		return
	}
	s.start(w, in, "scan", func(ctx context.Context, j *Job, a *app.App) (any, error) {
		sr, err := a.Scan(ctx, j.MappingID, j.Subpath)
		if err != nil {
			return nil, err
		}
		return map[string]any{"local": viewScan(sr.Local), "remote": viewScan(sr.Remote)}, nil
	})
}

func (s *Server) handleRunDiff(w http.ResponseWriter, r *http.Request) {
	var in runRequest
	if !decode(w, r, &in) {
		return
	}
	includeSame := in.Same
	renames := in.Renames
	s.start(w, in, "diff", func(ctx context.Context, j *Job, a *app.App) (any, error) {
		sr, d, err := a.Diff(ctx, j.MappingID, j.Subpath, diff.Options{IncludeSame: includeSame})
		if err != nil {
			return nil, err
		}
		if renames {
			diff.DetectRenames(d, diff.DefaultRenameOptions())
		}
		return viewDiff(sr, d), nil
	})
}

func (s *Server) handleRunPlan(w http.ResponseWriter, r *http.Request) {
	var in runRequest
	if !decode(w, r, &in) {
		return
	}
	s.start(w, in, "plan", func(ctx context.Context, j *Job, a *app.App) (any, error) {
		d, p, err := a.Plan(ctx, j.MappingID, j.Subpath, diff.Options{})
		if err != nil {
			return nil, err
		}
		return map[string]any{"plan": p, "diff": viewDiff(nil, d)}, nil
	})
}

// confirmWindow bounds how long a sync will hold the mapping lock waiting for
// the user. Long enough to read a plan and think; short enough that a tab
// closed mid-decision does not wedge the mapping until the process exits.
const confirmWindow = 10 * time.Minute

// syncResultView is what a finished sync publishes.
type syncResultView struct {
	Plan      *core.Plan            `json:"plan,omitempty"`
	Report    any                   `json:"report,omitempty"`
	Recovery  any                   `json:"recovery,omitempty"`
	Selection *diff.SelectionReport `json:"selection,omitempty"`
	Aborted   bool                  `json:"aborted,omitempty"`
	DryRun    bool                  `json:"dry_run"`
}

// handleRunSync runs a sync, pausing for approval before anything is applied.
//
// The plan is published while the job waits, and the job stays in
// awaiting_confirmation until the user answers. This is deliberately not "build
// a plan, then post it back to apply": between those two requests the files can
// change, and the user would be approving a plan that is no longer the one
// about to run. Here the approval attaches to the exact plan that executes,
// under the lock that has been held the whole time.
func (s *Server) handleRunSync(w http.ResponseWriter, r *http.Request) {
	var in runRequest
	if !decode(w, r, &in) {
		return
	}
	dryRun := !in.Apply
	opts := app.SyncOptions{
		Subpath: match.CleanUserPath(in.Subpath),
		DryRun:  dryRun, Verify: in.Verify, Renames: in.Renames,
		Only: in.Only,
	}

	s.start(w, in, "sync", func(ctx context.Context, j *Job, a *app.App) (any, error) {
		opts.Confirm = func(p *core.Plan, pendingSelection *diff.SelectionReport) bool {
			if dryRun {
				return true // nothing is written; there is nothing to approve.
			}
			if p.Summary.Operations() == 0 {
				return true
			}
			j.mu.Lock()
			j.Result = syncResultView{Plan: p, DryRun: dryRun, Selection: pendingSelection}
			j.mu.Unlock()
			j.setState(JobAwaitingConfirm)

			select {
			case ok := <-j.confirm:
				if ok {
					j.setState(JobRunning)
				}
				return ok
			case <-ctx.Done():
				return false
			case <-time.After(confirmWindow):
				return false
			}
		}

		out, err := a.Sync(ctx, j.MappingID, opts)
		if out == nil {
			return nil, err
		}
		return syncResultView{
			Plan: out.Plan, Report: out.Report, Recovery: out.Recovery,
			Selection: out.Selection, Aborted: out.Aborted, DryRun: dryRun,
		}, err
	})
}

func (s *Server) handleRunAdopt(w http.ResponseWriter, r *http.Request) {
	var in runRequest
	if !decode(w, r, &in) {
		return
	}
	s.start(w, in, "adopt", func(ctx context.Context, j *Job, a *app.App) (any, error) {
		return a.AdoptBaseline(ctx, j.MappingID, j.Subpath)
	})
}

func (s *Server) handleRunRecover(w http.ResponseWriter, r *http.Request) {
	var in runRequest
	if !decode(w, r, &in) {
		return
	}
	s.start(w, in, "recover", func(ctx context.Context, j *Job, a *app.App) (any, error) {
		return a.Recover(ctx, j.MappingID)
	})
}

func (s *Server) handleJobList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"jobs": s.jobs.List()})
}

func (s *Server) handleJobGet(w http.ResponseWriter, r *http.Request) {
	j, ok := s.jobs.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "no such job")
		return
	}
	writeJSON(w, http.StatusOK, j.snapshot())
}

func (s *Server) handleJobCancel(w http.ResponseWriter, r *http.Request) {
	if !s.jobs.Cancel(r.PathValue("id")) {
		writeErr(w, http.StatusNotFound, "not_found", "no such job")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleJobConfirm(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Approve bool `json:"approve"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !s.jobs.Confirm(r.PathValue("id"), in.Approve) {
		writeErr(w, http.StatusConflict, "not_waiting",
			"that job is not waiting for a decision")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleJobEvents streams a job's frames as server-sent events.
//
// A client reconnects with ?from=<next seq>, so a dropped stream or a page
// reload resumes exactly where it stopped. If the frames it missed have already
// been evicted it receives a gap frame first and knows to rebuild from the
// job's current state rather than from a partial stream.
func (s *Server) handleJobEvents(w http.ResponseWriter, r *http.Request) {
	j, ok := s.jobs.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", "no such job")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "error", "streaming unsupported")
		return
	}

	var from int64
	if v := r.URL.Query().Get("from"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &from)
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "keep-alive")
	// Without this a proxy, or a browser extension acting as one, may buffer
	// the stream and deliver progress in one lump at the end.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	sub := j.subscribe()
	defer j.unsubscribe(sub)

	ctx := r.Context()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()

	for {
		frames, gap := j.since(from)
		if gap {
			fmt.Fprintf(w, "event: gap\ndata: {}\n\n")
			if len(frames) > 0 {
				from = frames[0].Seq
			}
		}
		for _, f := range frames {
			b, err := jsonMarshal(f)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", f.Seq, b)
			from = f.Seq + 1
		}
		if len(frames) > 0 {
			flusher.Flush()
		}

		// Once the job is finished and its tail has been delivered, the stream
		// has nothing further to say. Closing lets the browser's EventSource
		// stop rather than reconnecting forever to a job that ended.
		snap := j.snapshot()
		if snap.State.terminal() {
			j.mu.Lock()
			caughtUp := from >= j.next
			j.mu.Unlock()
			if caughtUp {
				fmt.Fprintf(w, "event: end\ndata: {}\n\n")
				flusher.Flush()
				return
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-sub:
		case <-ping.C:
			// A comment frame keeps intermediaries from timing out an idle
			// stream during the long quiet stretch of a big directory walk.
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
