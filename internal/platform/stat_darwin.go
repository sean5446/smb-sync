//go:build darwin

package platform

import (
	"os"
	"syscall"
)

func statExtra(fi os.FileInfo) (uint64, int64) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0
	}
	return st.Ino, st.Birthtimespec.Nano()
}
