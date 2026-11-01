//go:build linux

package platform

import (
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

// Linux has RENAME_NOREPLACE, so this is atomic: no window exists in which
// another process could create the destination between a check and the rename.
func renameNoReplace(oldpath, newpath string) error {
	err := unix.Renameat2(unix.AT_FDCWD, oldpath, unix.AT_FDCWD, newpath, unix.RENAME_NOREPLACE)
	switch err {
	case nil:
		return nil
	case unix.EEXIST, unix.ENOTEMPTY:
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: fs.ErrExist}
	case unix.EINVAL, unix.ENOSYS, unix.EOPNOTSUPP:
		// Older kernels, or a filesystem that does not implement the flag.
		// Fall back to check-then-rename, which has a small race window but is
		// better than refusing to run.
		return renameCheckThenMove(oldpath, newpath)
	default:
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: err}
	}
}
