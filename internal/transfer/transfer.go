// Package transfer executes a plan.
//
// It is written against core.Store, so one implementation covers local-to-SMB,
// SMB-to-local, and local-to-local. The safety machinery is therefore also
// shared: there is no "simple path" that skips staging because both sides
// happen to be local.
//
// The invariant the whole package exists to maintain: a destination file's
// existing content is never destroyed until a complete, verified replacement
// exists beside it, and every step is recorded before the next begins.
package transfer

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/state"
)

type Engine struct {
	MappingID int
	Local     core.Store
	Remote    core.Store
	DB        *state.DB
	Sink      events.Sink
	Timeouts  core.Timeouts

	// Verify re-reads each staged file and compares a hash before promoting.
	// Off by default: it doubles the read cost, and the size check already
	// catches truncation, which is the common failure.
	Verify bool

	// DryRun reports what would happen and touches nothing.
	DryRun bool

	jobID     string
	rate      *rate
	filesDone int64

	mu           sync.Mutex
	reservedByte int64
}

// Report is the outcome of applying a plan.
type Report struct {
	JobID    string        `json:"job_id"`
	Copied   int           `json:"copied"`
	Deleted  int           `json:"deleted"`
	Created  int           `json:"created_dirs"`
	Skipped  int           `json:"skipped"`
	Failed   int           `json:"failed"`
	Bytes    int64         `json:"bytes"`
	Duration time.Duration `json:"duration_ns"`
	Failures []Failure     `json:"failures,omitempty"`
	DryRun   bool          `json:"dry_run"`
}

type Failure struct {
	Path   string `json:"path"`
	Action string `json:"action"`
	Error  string `json:"error"`
}

// Apply executes a plan in sequence order.
//
// One failed action does not abort the run: the rest of the plan is still
// worth completing, and every failure is journalled and reported. A plan that
// stopped at the first error would leave the user to work out how far it got.
func (e *Engine) Apply(ctx context.Context, plan *core.Plan) (*Report, error) {
	if e.Sink == nil {
		e.Sink = events.Discard
	}
	if e.Timeouts.TransferStall == 0 {
		e.Timeouts = core.DefaultTimeouts()
	}
	e.jobID = plan.ID
	e.rate = newRate()

	started := time.Now()
	rep := &Report{JobID: plan.ID, DryRun: e.DryRun}

	for _, a := range plan.Actions {
		if err := ctx.Err(); err != nil {
			rep.Duration = time.Since(started)
			return rep, err
		}
		if a.Status == core.ActionBlocked {
			rep.Skipped++
			continue
		}

		if err := e.one(ctx, a, rep); err != nil {
			if ctx.Err() != nil {
				rep.Duration = time.Since(started)
				return rep, ctx.Err()
			}
			rep.Failed++
			rep.Failures = append(rep.Failures, Failure{
				Path: a.DisplayPath, Action: string(a.Action), Error: err.Error(),
			})
			e.emit(events.Event{Type: events.ScanError, Phase: events.PhaseCopy,
				Path: a.DisplayPath, Error: err.Error()})
		}
	}

	rep.Bytes = e.rate.done()
	rep.Duration = time.Since(started)
	e.emit(events.Event{Type: events.JobDone, JobID: plan.ID,
		FilesDone: e.filesDone, BytesDone: rep.Bytes, At: time.Now()})
	return rep, nil
}

func (e *Engine) one(ctx context.Context, a core.PlanAction, rep *Report) error {
	src, dst, srcSide, err := e.sides(a.Action)
	if err != nil {
		return err
	}

	if e.DryRun {
		switch a.Action {
		case core.ActionCopyToLocal, core.ActionCopyToRemote:
			if a.Kind == core.KindDir {
				rep.Created++
			} else {
				rep.Copied++
				e.rate.add(a.BytesTotal)
			}
		case core.ActionDeleteLocal, core.ActionDeleteRemote:
			rep.Deleted++
		}
		return nil
	}

	switch a.Action {
	case core.ActionCopyToLocal, core.ActionCopyToRemote:
		if a.Kind == core.KindDir {
			if err := dst.MkdirAll(ctx, a.DisplayPath); err != nil {
				return err
			}
			rep.Created++
			return nil
		}
		if err := e.copyFile(ctx, src, dst, a, srcSide); err != nil {
			return err
		}
		e.filesDone++
		rep.Copied++
		return nil

	case core.ActionDeleteLocal, core.ActionDeleteRemote:
		if err := e.deletePath(ctx, dst, a); err != nil {
			return err
		}
		rep.Deleted++
		return nil

	default:
		rep.Skipped++
		return nil
	}
}

// sides maps an action to its source and destination stores.
func (e *Engine) sides(a core.Action) (src, dst core.Store, srcSide core.Side, err error) {
	switch a {
	case core.ActionCopyToRemote:
		return e.Local, e.Remote, core.SideLocal, nil
	case core.ActionCopyToLocal:
		return e.Remote, e.Local, core.SideRemote, nil
	case core.ActionDeleteRemote:
		return nil, e.Remote, core.SideRemote, nil
	case core.ActionDeleteLocal:
		return nil, e.Local, core.SideLocal, nil
	default:
		return nil, nil, "", fmt.Errorf("no transfer for action %q", a)
	}
}

func (e *Engine) emit(ev events.Event) {
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	ev.JobID = e.jobID
	ev.MappingID = e.MappingID
	e.Sink.Emit(ev)
}

// reserve and reserved track space committed by this job but not yet visible
// in the filesystem's free-space report, so two copies cannot both pass the
// same check and then exhaust the volume.
func (e *Engine) reserve(n int64) {
	e.mu.Lock()
	e.reservedByte += n
	e.mu.Unlock()
}

func (e *Engine) reserved() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.reservedByte
}

// Rate exposes current and average throughput for progress rendering.
func (e *Engine) Rate() (current, average float64) {
	if e.rate == nil {
		return 0, 0
	}
	return e.rate.current(), e.rate.average()
}
