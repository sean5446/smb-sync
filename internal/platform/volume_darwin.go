//go:build darwin

package platform

import (
	"path/filepath"
	"syscall"
)

// volumeID uses the device the filesystem was mounted from.
//
// macOS is a later target for this project, so this is deliberately the simple
// version: it is stable within a boot and across remounts of the same device,
// which is enough for development. A real APFS volume UUID needs DiskArbitration
// and belongs with the rest of the Phase 8 work.
func volumeID(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(abs, &st); err != nil {
		return "", err
	}
	return "dev:" + int8ToString(st.Mntfromname[:]), nil
}

func int8ToString(b []int8) string {
	buf := make([]byte, 0, len(b))
	for _, c := range b {
		if c == 0 {
			break
		}
		buf = append(buf, byte(c))
	}
	return string(buf)
}
