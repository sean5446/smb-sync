//go:build windows

package platform

import "golang.org/x/sys/windows"

func diskFree(path string) (total, free uint64, err error) {
	p, err := windows.UTF16PtrFromString(fixLongPath(path))
	if err != nil {
		return 0, 0, err
	}
	var freeToCaller, totalBytes, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeToCaller, &totalBytes, &totalFree); err != nil {
		return 0, 0, err
	}
	// freeToCaller honors per-user quotas, which is the number that actually
	// constrains this process.
	return totalBytes, freeToCaller, nil
}
