// Package events defines the transport-neutral event contract.
//
// The same payload reaches every adapter: the CLI renders it as text or NDJSON,
// and a UI forwards it unchanged. Adapters must not invent fields, because a
// contract test asserts the CLI and the UI describe the same job identically.
package events

import (
	"sync"
	"time"
)

type Type string

const (
	ScanStarted  Type = "scan.started"
	ScanProgress Type = "scan.progress"
	ScanBatch    Type = "scan.batch"
	ScanDone     Type = "scan.done"
	ScanError    Type = "scan.error"
	JobDone      Type = "job.done"
	JobError     Type = "job.error"
)

// Phase names what the job is actually doing, so a UI never claims "copying"
// while the app is hashing or renaming.
type Phase string

const (
	PhaseConnect Phase = "connect"
	PhaseEnum    Phase = "enum"
	PhaseScan    Phase = "scan"
	PhaseDiff    Phase = "diff"
	PhaseCopy    Phase = "copy"
	PhaseVerify  Phase = "verify"
	PhaseRename  Phase = "rename"
	PhaseReplace Phase = "replace"
	PhaseDelete  Phase = "delete"
	PhaseCleanup Phase = "cleanup"
)

// Event is the single progress payload shared by every adapter.
type Event struct {
	Type      Type      `json:"type"`
	JobID     string    `json:"job_id,omitempty"`
	MappingID int       `json:"mapping_id,omitempty"`
	Side      string    `json:"side,omitempty"`
	Phase     Phase     `json:"phase,omitempty"`
	Path      string    `json:"relpath,omitempty"`
	FilesDone int64     `json:"files_done,omitempty"`
	DirsDone  int64     `json:"dirs_done,omitempty"`
	BytesDone int64     `json:"bytes_done,omitempty"`
	Message   string    `json:"message,omitempty"`
	Error     string    `json:"error,omitempty"`
	At        time.Time `json:"started_at"`
}

// Sink receives events. Implementations must not block the caller: emitting is
// on the hot path of a scan.
type Sink interface {
	Emit(Event)
}

// SinkFunc adapts a function to a Sink.
type SinkFunc func(Event)

func (f SinkFunc) Emit(e Event) { f(e) }

// Discard drops every event.
var Discard Sink = SinkFunc(func(Event) {})

// Throttle coalesces progress events to at most one per interval, while always
// letting terminal events through.
//
// Without this a scan of a large share emits an event per entry and the
// rendering cost dominates the scan itself.
type Throttle struct {
	mu       sync.Mutex
	inner    Sink
	interval time.Duration
	last     time.Time
	pending  *Event
}

func NewThrottle(inner Sink, interval time.Duration) *Throttle {
	return &Throttle{inner: inner, interval: interval}
}

func (t *Throttle) Emit(e Event) {
	switch e.Type {
	case ScanProgress:
		t.mu.Lock()
		now := time.Now()
		if now.Sub(t.last) < t.interval {
			cp := e
			t.pending = &cp
			t.mu.Unlock()
			return
		}
		t.last = now
		t.pending = nil
		t.mu.Unlock()
		t.inner.Emit(e)
	default:
		// Terminal and lifecycle events always pass, preceded by any progress
		// update we were holding back, so the final counts are never stale.
		t.mu.Lock()
		p := t.pending
		t.pending = nil
		t.mu.Unlock()
		if p != nil {
			t.inner.Emit(*p)
		}
		t.inner.Emit(e)
	}
}
