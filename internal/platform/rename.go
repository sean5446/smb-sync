package platform

// RenameNoReplace renames a file and fails if the destination already exists.
//
// Go's os.Rename replaces the destination silently on POSIX, which would
// defeat the whole point of the staging sequence: the engine renames an
// existing target to a backup *first*, and a replacing rename would destroy
// that target instead of preserving it. SMB has no replace-if-exists rename
// either, so refusing to replace everywhere gives one contract, one code path,
// and one set of recovery states on every platform.
//
// It returns an error satisfying errors.Is(err, fs.ErrExist) when the
// destination is present.
func RenameNoReplace(oldpath, newpath string) error { return renameNoReplace(oldpath, newpath) }
