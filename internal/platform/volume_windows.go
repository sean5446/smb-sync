//go:build windows

package platform

import (
	"path/filepath"
	"syscall"
	"unsafe"
)

var (
	kernel32                          = syscall.NewLazyDLL("kernel32.dll")
	procGetVolumeNameForVolumeMountPt = kernel32.NewProc("GetVolumeNameForVolumeMountPointW")
	procGetVolumePathName             = kernel32.NewProc("GetVolumePathNameW")
)

// volumeID returns the volume GUID path, e.g. \\?\Volume{...}\.
//
// This is the identifier that survives a drive letter changing, which is the
// whole point: a USB disk that comes back as F: instead of E: is still the same
// volume and must keep its baseline.
func volumeID(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	mount, err := volumePathName(abs)
	if err != nil {
		return "", err
	}
	mountPtr, err := syscall.UTF16PtrFromString(mount)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, syscall.MAX_PATH+1)
	r, _, e := procGetVolumeNameForVolumeMountPt.Call(
		uintptr(unsafe.Pointer(mountPtr)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if r == 0 {
		return "", e
	}
	return "guid:" + syscall.UTF16ToString(buf), nil
}

// volumePathName finds the mount point that owns a path, which is what
// GetVolumeNameForVolumeMountPointW requires.
func volumePathName(abs string) (string, error) {
	p, err := syscall.UTF16PtrFromString(abs)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, syscall.MAX_PATH+1)
	r, _, e := procGetVolumePathName.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if r == 0 {
		return "", e
	}
	return syscall.UTF16ToString(buf), nil
}
