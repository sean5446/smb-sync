package core

import "time"

// Timeouts are per-phase budgets.
//
// A single global timeout is wrong in both directions: it either kills a
// healthy enumeration of a huge directory, or it is loose enough that a dead
// transfer sits there for minutes. Each phase gets the budget that matches how
// it actually makes progress.
type Timeouts struct {
	// Connect is a hard deadline on establishing a session.
	Connect time.Duration
	// ShareEnum is a hard deadline on listing shares.
	ShareEnum time.Duration
	// ListDir is a hard deadline on a single directory listing. Generous,
	// because a directory with 200k entries is slow but healthy.
	ListDir time.Duration
	// ScanStall cancels a scan that has completed no directory for this long.
	// This is a progress watchdog, not a total runtime limit: a scan may run for
	// hours as long as it keeps finishing directories.
	ScanStall time.Duration
	// TransferStall cancels a copy that has moved no bytes for this long.
	TransferStall time.Duration
	// Finalize bounds rename, replace, and cleanup operations.
	Finalize time.Duration
}

func DefaultTimeouts() Timeouts {
	return Timeouts{
		Connect:       10 * time.Second,
		ShareEnum:     30 * time.Second,
		ListDir:       120 * time.Second,
		ScanStall:     300 * time.Second,
		TransferStall: 30 * time.Second,
		Finalize:      60 * time.Second,
	}
}
