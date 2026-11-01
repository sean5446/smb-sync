package core

import (
	"errors"
	"io/fs"
)

var (
	// ErrVolumeOffline means a mapping's recorded volume identity is not
	// present. The mapping must refuse to scan rather than bind to whatever now
	// sits at the old path, which would diff a stranger's disk against the
	// baseline.
	ErrVolumeOffline = errors.New("mapping volume is offline")

	// ErrUnsafePath means a path from a scan cannot be used safely. The entry is
	// skipped and reported, never silently dropped.
	ErrUnsafePath = errors.New("unsafe path")

	// ErrStalled means a watchdog fired: an operation made no progress within
	// its phase budget.
	ErrStalled = errors.New("operation stalled")

	// ErrDiskFull means the destination ran out of space. It is distinguished
	// so the engine can report something actionable instead of a protocol code.
	ErrDiskFull = errors.New("destination is full")

	ErrCancelled = errors.New("cancelled")
	ErrNotFound  = errors.New("not found")
)

// IsNotExist reports whether an error means "this path is not there".
//
// It is centralised because every Store implementation must agree on it: the
// transfer engine decides whether to back up an existing target from this
// answer, and a wrong "not there" means overwriting a file with no backup.
func IsNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist)
}
