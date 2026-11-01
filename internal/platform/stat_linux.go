//go:build linux

package platform

import (
	"os"
	"syscall"
)

// Linux exposes the inode through Stat_t. Birth time needs statx and is not
// worth an extra syscall per entry during a scan, so creation time is left
// unknown; the baseline's first_seen covers that case.
func statExtra(fi os.FileInfo) (uint64, int64) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0
	}
	return st.Ino, 0
}
