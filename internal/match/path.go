package match

import (
	"fmt"
	"strings"
)

// Target says which platform's filesystem rules a path must satisfy.
//
// Validation is about the *destination*, not the machine we happen to be
// running on: a path read from SMB on Linux may still be written to a Windows
// disk later.
type Target int

const (
	TargetPOSIX Target = iota
	TargetWindows
)

// reservedWindows are device names that Windows resolves ahead of real files,
// with or without an extension. Writing to "CON.txt" talks to the console.
var reservedWindows = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// windowsForbidden are characters Windows rejects in a filename. ':' matters
// most: it opens an alternate data stream rather than creating a file.
const windowsForbidden = "<>:\"|?*\\"

// ValidateName checks a single directory-entry name from an untrusted source.
//
// A name is one path component and must never contain a separator. A server
// that returns "a/b" as one entry name is trying to create a nested path, or
// worse to climb out of the root once the name is joined; checking only the
// joined path would accept it, because "a/b" looks like a perfectly ordinary
// two-component relative path by then. This check has to happen before the
// join, not after.
func ValidateName(name string, target Target) error {
	if name == "" {
		return fmt.Errorf("%w: empty name", errUnsafe)
	}
	if name == "." || name == ".." {
		return fmt.Errorf("%w: %q is not a usable name", errUnsafe, name)
	}
	if strings.ContainsRune(name, '/') {
		return fmt.Errorf("%w: name %q contains a path separator", errUnsafe, name)
	}
	if strings.ContainsRune(name, 0) {
		return fmt.Errorf("%w: name %q contains a NUL byte", errUnsafe, name)
	}
	return validateComponent(name, target)
}

// ValidateRelPath checks a relative path from an untrusted source before it is
// used to build a local path.
//
// Paths arriving from a remote share are attacker-influenced input: anyone who
// can write to the server chooses them. These checks run before any local
// filesystem call, not after.
func ValidateRelPath(p string, target Target) error {
	if p == "" {
		return fmt.Errorf("%w: empty path", errUnsafe)
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("%w: contains NUL byte", errUnsafe)
	}

	// No backslash rewriting: a relative path here is already "/"-separated, and
	// on POSIX a backslash is an ordinary filename character.
	raw := p

	if strings.HasPrefix(raw, "/") {
		return fmt.Errorf("%w: absolute path %q", errUnsafe, p)
	}
	// A drive-relative or UNC prefix would escape the mapping root entirely.
	if len(raw) >= 2 && raw[1] == ':' {
		return fmt.Errorf("%w: drive-qualified path %q", errUnsafe, p)
	}

	for _, part := range strings.Split(raw, "/") {
		if part == "" {
			// Interior empty component: "a//b". Cleaned paths never have these,
			// so its presence here means the input was not cleaned.
			return fmt.Errorf("%w: empty path component in %q", errUnsafe, p)
		}
		if part == "." || part == ".." {
			return fmt.Errorf("%w: %q component in %q", errUnsafe, part, p)
		}
		if err := validateComponent(part, target); err != nil {
			return fmt.Errorf("%w in %q", err, p)
		}
	}
	return nil
}

func validateComponent(part string, target Target) error {
	if target != TargetWindows {
		return nil
	}
	if strings.ContainsAny(part, windowsForbidden) {
		return fmt.Errorf("%w: component %q contains a character Windows forbids", errUnsafe, part)
	}
	// Windows silently strips trailing dots and spaces, so "report." and
	// "report" become the same file. That turns an intended create into an
	// overwrite of an unrelated file.
	if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
		return fmt.Errorf("%w: component %q ends in a dot or space", errUnsafe, part)
	}
	base := part
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if reservedWindows[strings.ToUpper(base)] {
		return fmt.Errorf("%w: component %q is a reserved device name", errUnsafe, part)
	}
	return nil
}

// Contains reports whether child stays inside root once both are cleaned.
//
// This is the belt to ValidateRelPath's braces: it is checked again after the
// destination path is actually built, because that is the value that gets
// opened.
func Contains(root, child string) bool {
	root = Clean(root)
	child = Clean(child)
	if root == "" {
		return true
	}
	if child == root {
		return true
	}
	return strings.HasPrefix(child, root+"/")
}

// TargetForGOOS maps a GOOS value to the filename rules that apply there.
func TargetForGOOS(goos string) Target {
	if goos == "windows" {
		return TargetWindows
	}
	return TargetPOSIX
}
