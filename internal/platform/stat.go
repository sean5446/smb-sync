package platform

import "os"

// StatExtra pulls the metadata that os.FileInfo does not expose portably.
//
// fileID is a stable per-volume file identity (inode on POSIX) used to confirm
// or veto a rename pair; createNS is the creation time where the platform keeps
// one. Both are zero when unavailable, and zero always means "unknown", never
// "matches".
func StatExtra(fi os.FileInfo) (fileID uint64, createNS int64) { return statExtra(fi) }
