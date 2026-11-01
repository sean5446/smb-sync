//go:build linux || darwin

package platform

import "golang.org/x/sys/unix"

func diskFree(path string) (total, free uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize)
	// Bavail, not Bfree: blocks reserved for root are not available to us, and
	// counting them would let a copy start that cannot finish.
	return st.Blocks * bs, st.Bavail * bs, nil
}
