//go:build windows

package platform

import (
	"os"
	"syscall"
)

// Windows gives creation time directly from the directory listing. The file
// index is not in Win32FileAttributeData and would need an open handle per
// file, which is exactly the per-file round trip a scan must avoid, so it is
// left unknown.
func statExtra(fi os.FileInfo) (uint64, int64) {
	d, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return 0, 0
	}
	return 0, d.CreationTime.Nanoseconds()
}
