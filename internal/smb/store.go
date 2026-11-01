package smb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"

	smb2 "github.com/cloudsoda/go-smb2"

	"github.com/sean5446/smb-sync/internal/core"
)

var _ core.Store = (*ShareLister)(nil)

// rel resolves a mapping-relative path to a share path, re-checking
// containment immediately before the network call.
func (s *ShareLister) rel(r string) (string, error) {
	if err := core.CheckContained("", r); err != nil {
		return "", err
	}
	return s.join(r), nil
}

// ctxShare applies a deadline and returns a context-scoped share handle.
//
// go-smb2 scopes the context to the Share rather than to each call, so every
// operation has to go through this. Forgetting it is how an operation ends up
// with no deadline at all.
func (s *ShareLister) ctxShare(ctx context.Context, d time.Duration) (*smb2.Share, context.CancelFunc) {
	c, cancel := context.WithTimeout(ctx, d)
	return s.share.WithContext(c), cancel
}

func (s *ShareLister) Open(ctx context.Context, rel string, offset int64) (io.ReadCloser, error) {
	p, err := s.rel(rel)
	if err != nil {
		return nil, err
	}
	// No timeout on the handle itself: a large file legitimately takes a long
	// time to stream. The transfer watchdog covers a stalled read by observing
	// that no bytes moved.
	f, err := s.share.WithContext(ctx).Open(p)
	if err != nil {
		return nil, translate(err)
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
	}
	return f, nil
}

func (s *ShareLister) Create(ctx context.Context, rel string, appendTo bool) (io.WriteCloser, error) {
	p, err := s.rel(rel)
	if err != nil {
		return nil, err
	}
	sh := s.share.WithContext(ctx)
	if !appendTo {
		f, err := sh.Create(p)
		return f, translate(err)
	}
	f, err := sh.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	return f, translate(err)
}

func (s *ShareLister) MkdirAll(ctx context.Context, rel string) error {
	p, err := s.rel(rel)
	if err != nil {
		return err
	}
	sh, cancel := s.ctxShare(ctx, s.timeouts.Finalize)
	defer cancel()
	err = sh.MkdirAll(p, 0o755)
	// MkdirAll on a path that already exists as a directory is success, but
	// servers differ on what they report, so treat "already there" as done.
	if err != nil && errors.Is(translate(err), fs.ErrExist) {
		return nil
	}
	return translate(err)
}

// Rename does not replace an existing destination. SMB has no
// replace-if-exists rename, so this is the protocol's own behavior rather than
// a restriction imposed here.
func (s *ShareLister) Rename(ctx context.Context, from, to string) error {
	src, err := s.rel(from)
	if err != nil {
		return err
	}
	dst, err := s.rel(to)
	if err != nil {
		return err
	}
	sh, cancel := s.ctxShare(ctx, s.timeouts.Finalize)
	defer cancel()
	return translate(sh.Rename(src, dst))
}

func (s *ShareLister) Remove(ctx context.Context, rel string) error {
	p, err := s.rel(rel)
	if err != nil {
		return err
	}
	sh, cancel := s.ctxShare(ctx, s.timeouts.Finalize)
	defer cancel()
	return translate(sh.Remove(p))
}

func (s *ShareLister) Stat(ctx context.Context, rel string) (core.DirEntry, error) {
	p, err := s.rel(rel)
	if err != nil {
		return core.DirEntry{}, err
	}
	sh, cancel := s.ctxShare(ctx, s.timeouts.Finalize)
	defer cancel()

	fi, err := sh.Lstat(p)
	if err != nil {
		return core.DirEntry{}, translate(err)
	}

	e := core.DirEntry{Name: path.Base(p), Kind: core.KindFile, MTimeNS: fi.ModTime().UnixNano()}
	if fi.IsDir() {
		e.Kind = core.KindDir
	} else {
		e.Size = fi.Size()
	}
	if st, ok := fi.Sys().(*smb2.FileStat); ok && st != nil {
		e.Attrs = st.FileAttributes
		e.FileID = st.FileId
		if !st.CreationTime.IsZero() {
			e.CreateTimeNS = st.CreationTime.UnixNano()
		}
		if st.ReparsePointTag != 0 {
			e.Kind = core.KindSymlink
		}
	}
	return e, nil
}

func (s *ShareLister) Chtimes(ctx context.Context, rel string, mtimeNS int64) error {
	p, err := s.rel(rel)
	if err != nil {
		return err
	}
	sh, cancel := s.ctxShare(ctx, s.timeouts.Finalize)
	defer cancel()
	t := time.Unix(0, mtimeNS)
	return translate(sh.Chtimes(p, t, t))
}

// translate maps library errors onto the sentinels the engine branches on.
//
// The engine decides whether to back up an existing target from IsNotExist, so
// a misclassified error here means overwriting a file without a backup. Erring
// toward "I could not tell" is always safer than erring toward "not there".
func translate(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) {
		return err
	}
	msg := err.Error()
	switch {
	case containsAny(msg, "STATUS_OBJECT_NAME_NOT_FOUND", "STATUS_OBJECT_PATH_NOT_FOUND",
		"STATUS_NO_SUCH_FILE", "no such file"):
		return fmt.Errorf("%w: %v", fs.ErrNotExist, err)
	case containsAny(msg, "STATUS_OBJECT_NAME_COLLISION", "STATUS_OBJECT_NAME_EXISTS",
		"already exists", "file exists"):
		return fmt.Errorf("%w: %v", fs.ErrExist, err)
	case containsAny(msg, "STATUS_DISK_FULL", "STATUS_QUOTA_EXCEEDED"):
		return fmt.Errorf("%w: %v", core.ErrDiskFull, err)
	}
	return err
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
