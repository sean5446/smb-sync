//go:build windows

package platform

import (
	"io/fs"
	"os"

	"golang.org/x/sys/windows"
)

// MoveFileEx without MOVEFILE_REPLACE_EXISTING fails when the destination
// exists, which is exactly the contract. Go's os.Rename passes the replace
// flag, so it cannot be used here.
func renameNoReplace(oldpath, newpath string) error {
	from, err := windows.UTF16PtrFromString(fixLongPath(oldpath))
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(fixLongPath(newpath))
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, 0); err != nil {
		if err == windows.ERROR_ALREADY_EXISTS || err == windows.ERROR_FILE_EXISTS {
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: fs.ErrExist}
		}
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: err}
	}
	return nil
}
