package core

import (
	"context"
	"fmt"
	"path"
	"strings"
)

// DirEntry is one child of a directory as reported by a listing.
//
// Everything here must come from the directory listing itself. Issuing a stat
// per file is what makes existing tools unusable on a large share: it turns one
// round trip into hundreds of thousands.
type DirEntry struct {
	Name         string
	Kind         Kind
	Size         int64
	MTimeNS      int64
	CreateTimeNS int64
	Attrs        uint32
	FileID       uint64
}

// Lister is the one thing a scannable endpoint must provide.
//
// Both a local directory and an SMB share implement it, so the walker, the
// worker pool, the watchdog, and the classifier are written once and do not
// branch on endpoint kind. That is also what makes local-to-local sync fall out
// for free, and what lets the whole scanner be tested with no network.
type Lister interface {
	// ListDir lists one directory relative to the endpoint root. relDir is "" for
	// the root itself and uses "/" separators.
	//
	// It must honor ctx: cancellation has to interrupt a slow server, which is
	// precisely what a mounted share cannot offer.
	ListDir(ctx context.Context, relDir string) ([]DirEntry, error)

	// Describe returns a short human label for errors and logs. It must never
	// contain a password.
	Describe() string

	Close() error
}

// CheckContained verifies a relative path stays inside a root once joined.
//
// This is the last check before a real filesystem call. ValidateRelPath has
// already rejected the obvious escapes; this catches anything that slipped
// through, including a path assembled by code rather than read from a listing.
func CheckContained(root, rel string) error {
	if rel == "" {
		return fmt.Errorf("%w: empty relative path", ErrUnsafePath)
	}

	r := strings.ReplaceAll(rel, "\\", "/")
	if strings.HasPrefix(r, "/") {
		return fmt.Errorf("%w: %q is absolute", ErrUnsafePath, rel)
	}
	if strings.ContainsRune(r, 0) {
		return fmt.Errorf("%w: %q contains a NUL byte", ErrUnsafePath, rel)
	}
	if len(r) >= 2 && r[1] == ':' {
		return fmt.Errorf("%w: %q is drive-qualified", ErrUnsafePath, rel)
	}

	// Inspect the raw components. Cleaning first would defeat the check:
	// path.Clean("/" + "../x") is "/x", because Clean discards a leading ".."
	// at the root. The escape disappears before it can be detected, and the
	// subsequent Join against the real root then escapes for real.
	for _, part := range strings.Split(r, "/") {
		if part == ".." {
			return fmt.Errorf("%w: %q escapes the mapping root", ErrUnsafePath, rel)
		}
	}
	if path.Clean(r) == "." {
		return fmt.Errorf("%w: %q resolves to the root itself", ErrUnsafePath, rel)
	}
	return nil
}
