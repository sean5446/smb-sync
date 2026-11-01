package httpui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
)

// JobState is the lifecycle of one UI-initiated operation.
type JobState string

const (
	JobRunning JobState = "running"
	// JobAwaitingConfirm is a sync that has built its plan and is holding the
	// mapping lock while the user decides. The lock heartbeat keeps running, so
	// nothing else can start on this mapping in the meantime, which is the
	// point: the plan the user approves is the plan that gets applied.
	JobAwaitingConfirm JobState = "awaiting_confirmation"
	JobDone            JobState = "done"
	JobFailed          JobState = "failed"
	JobCancelled       JobState = "cancelled"
	JobAborted         JobState = "aborted"
)

func (s JobState) terminal() bool {
	return s == JobDone || s == JobFailed || s == JobCancelled || s == JobAborted
}

// eventRing bounds how much history one job keeps.
//
// A scan of a large share emits far more events than any UI can show. Keeping
// the tail is enough to redraw after a reload; a client that has fallen further
// behind than this is told so explicitly rather than being handed a silently
// incomplete stream.
const eventRing = 2000

// frameKind distinguishes the two things the stream carries.
//
// Core progress events go through verbatim, because the events package is the
// shared contract and an adapter must not add fields to it. State transitions
// are the adapter's own concern and travel as a separate frame, which tells the
// client to re-read the job rather than trying to encode a plan into an event.
type frameKind string

const (
	frameEvent frameKind = "event"
	frameState frameKind = "state"
	// frameGap tells a reconnecting client that events it never saw have
	// already been evicted, so its view is incomplete and should be rebuilt
	// from the job's current state.
	frameGap frameKind = "gap"
)

type Frame struct {
	Seq   int64         `json:"seq"`
	Kind  frameKind     `json:"kind"`
	Event *events.Event `json:"event,omitempty"`
	State JobState      `json:"state,omitempty"`
}

// JobView is the JSON shape of a job.
//
// It is separate from Job because Job carries a mutex and the subscriber set,
// and handing those to a caller by value is both meaningless and a bug vet will
// find. Every read of a job goes through a snapshot, so no handler can observe
// a half-updated one.
type JobView struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	MappingID int      `json:"mapping_id"`
	Subpath   string   `json:"subpath,omitempty"`
	State     JobState `json:"state"`
	StartedAt int64    `json:"started_at"`
	EndedAt   int64    `json:"ended_at,omitempty"`
	Error     string   `json:"error,omitempty"`
	// Result is whatever the operation produced, shaped by the handler that
	// started it. It is only populated once the job reaches a terminal state,
	// except for a sync, which publishes its plan while awaiting confirmation.
	Result any `json:"result,omitempty"`
}

// Job is one running or finished operation.
type Job struct {
	ID        string
	Kind      string
	MappingID int
	Subpath   string
	State     JobState
	StartedAt int64
	EndedAt   int64
	Error     string
	Result    any

	mu      sync.Mutex
	ring    []Frame
	first   int64
	next    int64
	subs    map[chan struct{}]struct{}
	cancel  context.CancelFunc
	confirm chan bool
}

func (j *Job) snapshot() JobView {
	j.mu.Lock()
	defer j.mu.Unlock()
	return JobView{
		ID: j.ID, Kind: j.Kind, MappingID: j.MappingID, Subpath: j.Subpath,
		State: j.State, StartedAt: j.StartedAt, EndedAt: j.EndedAt,
		Error: j.Error, Result: j.Result,
	}
}

// push appends a frame and wakes every subscriber.
//
// The send is non-blocking into a one-deep channel: a subscriber that has not
// caught up does not need another wakeup, and must never be able to stall the
// scan that is producing the events.
func (j *Job) push(f Frame) {
	j.mu.Lock()
	f.Seq = j.next
	j.next++
	j.ring = append(j.ring, f)
	if len(j.ring) > eventRing {
		drop := len(j.ring) - eventRing
		j.ring = append(j.ring[:0], j.ring[drop:]...)
		j.first += int64(drop)
	}
	subs := make([]chan struct{}, 0, len(j.subs))
	for c := range j.subs {
		subs = append(subs, c)
	}
	j.mu.Unlock()

	for _, c := range subs {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

func (j *Job) emit(e events.Event) { j.push(Frame{Kind: frameEvent, Event: &e}) }

func (j *Job) setState(s JobState) {
	j.mu.Lock()
	j.State = s
	if s.terminal() {
		j.EndedAt = time.Now().UnixNano()
	}
	j.mu.Unlock()
	j.push(Frame{Kind: frameState, State: s})
}

// since returns the frames at or after seq, plus whether a gap was skipped.
func (j *Job) since(seq int64) ([]Frame, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if seq < j.first {
		out := make([]Frame, len(j.ring))
		copy(out, j.ring)
		return out, true
	}
	i := int(seq - j.first)
	if i >= len(j.ring) {
		return nil, false
	}
	out := make([]Frame, len(j.ring)-i)
	copy(out, j.ring[i:])
	return out, false
}

func (j *Job) subscribe() chan struct{} {
	c := make(chan struct{}, 1)
	j.mu.Lock()
	if j.subs == nil {
		j.subs = map[chan struct{}]struct{}{}
	}
	j.subs[c] = struct{}{}
	j.mu.Unlock()
	// Wake immediately so a subscriber that attaches to an already-finished job
	// does not block waiting for an event that will never come.
	select {
	case c <- struct{}{}:
	default:
	}
	return c
}

func (j *Job) unsubscribe(c chan struct{}) {
	j.mu.Lock()
	delete(j.subs, c)
	j.mu.Unlock()
}

// jobSink forwards core events into a job's stream.
type jobSink struct{ j *Job }

func (s jobSink) Emit(e events.Event) { s.j.emit(e) }

// Jobs owns every job this process has run.
type Jobs struct {
	mu     sync.Mutex
	byID   map[string]*Job
	order  []string
	active map[int]string // mapping id -> running job id
	keep   int
}

// ErrBusy is returned when a mapping already has a job in flight. It carries
// the running job's id so the UI can attach to it instead of starting a second
// one, which is what makes a page reload reattach rather than restart.
type ErrBusy struct {
	JobID     string
	MappingID int
}

func (e ErrBusy) Error() string {
	return fmt.Sprintf("mapping %d already has job %s running", e.MappingID, e.JobID)
}

func NewJobs() *Jobs {
	return &Jobs{byID: map[string]*Job{}, active: map[int]string{}, keep: 50}
}

func newJobID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("job%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// Start registers a job for a mapping and runs fn in the background.
//
// fn returns the result to publish. Returning an error moves the job to failed,
// except for cancellation, which is a distinct state because the user asking to
// stop is not a failure to report as one.
func (m *Jobs) Start(parent context.Context, kind string, mappingID int, subpath string,
	fn func(ctx context.Context, j *Job) (any, error)) (*Job, error) {

	m.mu.Lock()
	if id, ok := m.active[mappingID]; ok {
		m.mu.Unlock()
		return nil, ErrBusy{JobID: id, MappingID: mappingID}
	}

	ctx, cancel := context.WithCancel(parent)
	j := &Job{
		ID: newJobID(), Kind: kind, MappingID: mappingID, Subpath: subpath,
		State: JobRunning, StartedAt: time.Now().UnixNano(),
		cancel: cancel, confirm: make(chan bool, 1),
	}
	m.byID[j.ID] = j
	m.order = append(m.order, j.ID)
	m.active[mappingID] = j.ID
	m.prune()
	m.mu.Unlock()

	go func() {
		defer cancel()
		res, err := fn(ctx, j)

		j.mu.Lock()
		j.Result = res
		j.mu.Unlock()

		switch {
		case err == nil:
			j.setState(JobDone)
		case errors.Is(err, context.Canceled), errors.Is(err, core.ErrCancelled):
			j.setState(JobCancelled)
		default:
			j.mu.Lock()
			j.Error = err.Error()
			j.mu.Unlock()
			j.setState(JobFailed)
		}

		m.mu.Lock()
		if m.active[mappingID] == j.ID {
			delete(m.active, mappingID)
		}
		m.mu.Unlock()
	}()

	return j, nil
}

// prune drops the oldest finished jobs. Callers hold m.mu.
func (m *Jobs) prune() {
	for len(m.order) > m.keep {
		id := m.order[0]
		if j, ok := m.byID[id]; ok && !j.State.terminal() {
			// Never evict something still running, however old.
			break
		}
		m.order = m.order[1:]
		delete(m.byID, id)
	}
}

func (m *Jobs) Get(id string) (*Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.byID[id]
	return j, ok
}

// Active returns the running job for a mapping, if any.
func (m *Jobs) Active(mappingID int) (*Job, bool) {
	m.mu.Lock()
	id, ok := m.active[mappingID]
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	return m.Get(id)
}

// List returns job snapshots, newest first.
func (m *Jobs) List() []JobView {
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	byID := make(map[string]*Job, len(m.byID))
	for k, v := range m.byID {
		byID[k] = v
	}
	m.mu.Unlock()

	out := make([]JobView, 0, len(ids))
	for i := len(ids) - 1; i >= 0; i-- {
		if j, ok := byID[ids[i]]; ok {
			out = append(out, j.snapshot())
		}
	}
	return out
}

// Cancel stops a job. Cancelling an already-finished job is a no-op.
func (m *Jobs) Cancel(id string) bool {
	j, ok := m.Get(id)
	if !ok {
		return false
	}
	// A job waiting for confirmation is not blocked on ctx, so release it too.
	select {
	case j.confirm <- false:
	default:
	}
	j.cancel()
	return true
}

// Confirm answers a job that is awaiting confirmation.
func (m *Jobs) Confirm(id string, approve bool) bool {
	j, ok := m.Get(id)
	if !ok {
		return false
	}
	j.mu.Lock()
	waiting := j.State == JobAwaitingConfirm
	j.mu.Unlock()
	if !waiting {
		return false
	}
	select {
	case j.confirm <- approve:
		return true
	default:
		return false
	}
}

// StopAll cancels every running job, for shutdown.
func (m *Jobs) StopAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.active))
	for _, id := range m.active {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Cancel(id)
	}
}
