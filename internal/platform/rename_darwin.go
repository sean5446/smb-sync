//go:build darwin

package platform

// macOS has renamex_np with RENAME_EXCL, but it is not exposed by
// golang.org/x/sys/unix, and macOS is a deferred target for this project.
// Check-then-rename is used here instead: the race window is between the stat
// and the rename, and the engine holds a per-mapping lock across the whole
// operation, so the only exposure is another application writing into the
// destination at that instant.
//
// Before macOS becomes a supported target this must be replaced with a
// renamex_np syscall, and there is a test asserting the no-replace contract
// that will keep working either way.
func renameNoReplace(oldpath, newpath string) error {
	return renameCheckThenMove(oldpath, newpath)
}
