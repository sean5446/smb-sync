package platform

import (
	"io/fs"
	"os"
)

// renameCheckThenMove is the portable fallback: refuse if the destination
// exists, then rename.
//
// The gap between the check and the rename is a race. The engine holds a
// per-mapping lock, so another copy of this app cannot be in the window; only
// an unrelated process writing into the destination could be, and that is a
// situation no rename primitive would make safe anyway.
func renameCheckThenMove(oldpath, newpath string) error {
	if _, err := os.Lstat(newpath); err == nil {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: fs.ErrExist}
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(oldpath, newpath)
}
