// Package localfs lists a local directory tree as a core.Lister.
package localfs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/platform"
)

// Lister reads directories under a local root.
type Lister struct {
	root string
}

// Open prepares a lister for root, verifying it exists and is a directory.
func Open(root string) (*Lister, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", abs)
	}
	return &Lister{root: abs}, nil
}

func (l *Lister) Root() string { return l.root }

// VerifyVolume checks that the root still lives on the expected volume.
//
// An empty wantID skips the check, which is what a mapping that has never
// recorded one does. A mismatch is an error rather than a warning: continuing
// would compare the wrong disk against the baseline.
func (l *Lister) VerifyVolume(wantID string) error {
	if wantID == "" {
		return nil
	}
	got, err := platform.VolumeID(l.root)
	if err != nil {
		return fmt.Errorf("%w: cannot identify volume at %s: %v", core.ErrVolumeOffline, l.root, err)
	}
	if got == "" {
		return fmt.Errorf("%w: volume at %s could not be identified", core.ErrVolumeOffline, l.root)
	}
	if got != wantID {
		return fmt.Errorf("%w: %s is on volume %s, expected %s", core.ErrVolumeOffline, l.root, got, wantID)
	}
	return nil
}

func (l *Lister) Describe() string { return l.root }

func (l *Lister) Close() error { return nil }

// ListDir lists one directory relative to the root.
func (l *Lister) ListDir(ctx context.Context, relDir string) ([]core.DirEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := l.root
	if relDir != "" {
		dir = filepath.Join(l.root, filepath.FromSlash(relDir))
	}

	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	out := make([]core.DirEntry, 0, len(des))
	for _, de := range des {
		// Cancellation is checked inside the loop: a directory with hundreds of
		// thousands of entries is one "operation" but takes real time.
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		e := core.DirEntry{Name: de.Name(), Kind: kindOf(de)}

		// os.ReadDir's Info() is a local stat. That is fine here and is not what
		// rule 2 forbids: the rule is about per-file *network* round trips. A
		// local stat is sub-microsecond and there is no listing-carried
		// alternative on POSIX.
		fi, ierr := de.Info()
		if ierr != nil {
			// Report it rather than dropping it: a file that vanished mid-scan
			// or that we cannot read must not look like a deletion.
			e.Kind = core.KindOther
			out = append(out, e)
			continue
		}
		if e.Kind == core.KindFile {
			e.Size = fi.Size()
		}
		e.MTimeNS = fi.ModTime().UnixNano()
		e.FileID, e.CreateTimeNS = platform.StatExtra(fi)
		out = append(out, e)
	}
	return out, nil
}

func kindOf(de os.DirEntry) core.Kind {
	switch {
	case de.IsDir():
		return core.KindDir
	case de.Type()&os.ModeSymlink != 0:
		return core.KindSymlink
	case de.Type().IsRegular():
		return core.KindFile
	default:
		return core.KindOther
	}
}
