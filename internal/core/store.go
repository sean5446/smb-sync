package core

import (
	"context"
	"io"
)

// Store is a readable and writable endpoint.
//
// It extends Lister with the operations the transfer engine needs. Both a
// local directory and an SMB share implement it, so the engine, the staging
// and promotion sequence, the free-space check, and recovery are written once
// and never branch on which side they are talking to. A local-to-local sync is
// the same code with a different Store.
//
// Every method takes a context and must honor it: a stalled server has to
// become a cancellable error, never a hang.
type Store interface {
	Lister

	// Open reads a file starting at offset. A non-zero offset is used when
	// resuming an interrupted copy.
	Open(ctx context.Context, rel string, offset int64) (io.ReadCloser, error)

	// Create opens a file for writing, truncating it. With appendTo set it
	// opens for append instead, which is how a resumed copy continues an
	// existing staging file.
	Create(ctx context.Context, rel string, appendTo bool) (io.WriteCloser, error)

	// MkdirAll creates a directory and any missing parents.
	MkdirAll(ctx context.Context, rel string) error

	// Rename moves a path. It must NOT silently replace an existing target:
	// SMB has no replace-if-exists rename, so the engine never relies on one
	// and the local implementations match that contract deliberately. Callers
	// get the rename-to-backup-then-promote sequence on every platform, which
	// means one code path and one set of recovery states.
	Rename(ctx context.Context, from, to string) error

	// Remove deletes a file or an empty directory.
	Remove(ctx context.Context, rel string) error

	// Stat reports one path. The returned error must satisfy
	// errors.Is(err, fs.ErrNotExist) when the path is absent, because the
	// engine branches on that to decide whether a target needs backing up.
	Stat(ctx context.Context, rel string) (DirEntry, error)

	// Statfs reports total and available bytes, for the pre-flight free-space
	// check. The engine refuses to start a copy it cannot verify will fit.
	Statfs(ctx context.Context) (total, free uint64, err error)

	// Chtimes sets the modification time, so a copied file keeps its original
	// timestamp and does not look modified on the next comparison.
	Chtimes(ctx context.Context, rel string, mtimeNS int64) error
}

// Exists reports whether a path is present, distinguishing "absent" from
// "could not tell". An error other than not-exist is returned, because
// treating an unreadable path as absent is how a transfer overwrites
// something it should have backed up.
func Exists(ctx context.Context, s Store, rel string) (bool, error) {
	_, err := s.Stat(ctx, rel)
	if err == nil {
		return true, nil
	}
	if IsNotExist(err) {
		return false, nil
	}
	return false, err
}
