package platform

// DiskFree reports total and available bytes on the filesystem holding path.
//
// The transfer engine refuses to start a copy it cannot verify will fit, so a
// failure here is a refusal to proceed, never an assumption that there is room.
func DiskFree(path string) (total, free uint64, err error) { return diskFree(path) }
