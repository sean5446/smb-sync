package localfs

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/platform"
)

var _ core.Store = (*Lister)(nil)

// abs resolves a relative path against the root.
//
// Callers have already validated the path, but this re-checks containment
// because it is the last point before a real filesystem call and the cost of
// being wrong here is writing outside the mapping.
func (l *Lister) abs(rel string) (string, error) {
	if err := core.CheckContained(l.root, rel); err != nil {
		return "", err
	}
	joined := filepath.Join(l.root, filepath.FromSlash(rel))

	// Check the result of the join as well, not just the input. This is the
	// value that gets opened, and a second cheap check here is the difference
	// between a logic slip upstream being contained and it writing outside the
	// mapping.
	if joined != l.root && !strings.HasPrefix(joined, l.root+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %q resolves outside %s", core.ErrUnsafePath, rel, l.root)
	}
	return joined, nil
}

func (l *Lister) Open(ctx context.Context, rel string, offset int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := l.abs(rel)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

func (l *Lister) Create(ctx context.Context, rel string, appendTo bool) (io.WriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := l.abs(rel)
	if err != nil {
		return nil, err
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if appendTo {
		flags = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	}
	return os.OpenFile(p, flags, 0o644)
}

func (l *Lister) MkdirAll(ctx context.Context, rel string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := l.abs(rel)
	if err != nil {
		return err
	}
	return os.MkdirAll(p, 0o755)
}

// Rename refuses to replace an existing destination; see
// platform.RenameNoReplace for why that contract is enforced everywhere.
func (l *Lister) Rename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	src, err := l.abs(from)
	if err != nil {
		return err
	}
	dst, err := l.abs(to)
	if err != nil {
		return err
	}
	return platform.RenameNoReplace(src, dst)
}

func (l *Lister) Remove(ctx context.Context, rel string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := l.abs(rel)
	if err != nil {
		return err
	}
	return os.Remove(p)
}

func (l *Lister) Stat(ctx context.Context, rel string) (core.DirEntry, error) {
	if err := ctx.Err(); err != nil {
		return core.DirEntry{}, err
	}
	p, err := l.abs(rel)
	if err != nil {
		return core.DirEntry{}, err
	}
	// Lstat, not Stat: a symlink must be reported as a symlink rather than as
	// whatever it points at, which may be outside the mapping entirely.
	fi, err := os.Lstat(p)
	if err != nil {
		return core.DirEntry{}, err
	}

	e := core.DirEntry{Name: filepath.Base(p), Kind: core.KindFile, MTimeNS: fi.ModTime().UnixNano()}
	switch {
	case fi.IsDir():
		e.Kind = core.KindDir
	case fi.Mode()&os.ModeSymlink != 0:
		e.Kind = core.KindSymlink
	case !fi.Mode().IsRegular():
		e.Kind = core.KindOther
	default:
		e.Size = fi.Size()
	}
	e.FileID, e.CreateTimeNS = platform.StatExtra(fi)
	return e, nil
}

func (l *Lister) Chtimes(ctx context.Context, rel string, mtimeNS int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := l.abs(rel)
	if err != nil {
		return err
	}
	t := time.Unix(0, mtimeNS)
	return os.Chtimes(p, t, t)
}

func (l *Lister) Statfs(ctx context.Context) (total, free uint64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	return platform.DiskFree(l.root)
}
