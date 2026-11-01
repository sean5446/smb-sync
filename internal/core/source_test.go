package core

import (
	"errors"
	"testing"
)

// CheckContained is the last guard before a real filesystem call on both the
// local and SMB stores, so it is worth testing directly rather than only
// through them.
//
// Regression: an earlier version cleaned the path first, and
// path.Clean("/" + "../outside") is "/outside" — Clean discards a leading ".."
// at the root, so the escape vanished before it could be detected and the
// later Join against the real root escaped for real.
func TestCheckContainedRejectsEscapes(t *testing.T) {
	bad := []string{
		"../outside.txt",
		"a/../../outside.txt",
		"../../etc/passwd",
		"..",
		"/absolute/path",
		"C:/Windows",
		"a\\..\\..\\b",
		"",
		".",
		"a/b\x00c",
	}
	for _, p := range bad {
		if err := CheckContained("/root", p); err == nil {
			t.Errorf("CheckContained(%q) should be refused", p)
		} else if !errors.Is(err, ErrUnsafePath) {
			t.Errorf("%q: error should wrap ErrUnsafePath, got %v", p, err)
		}
	}
}

func TestCheckContainedAllowsOrdinaryPaths(t *testing.T) {
	good := []string{
		"a.txt",
		"Movies/a.mkv",
		"Movies/Sub Dir/file.txt",
		"a/b/c/d/e.mkv",
		// A backslash is a legal POSIX filename character, and "..foo" is an
		// ordinary name rather than a traversal.
		`Caf\xe9.txt`,
		"..foo",
		"foo..",
		"a/..b/c",
	}
	for _, p := range good {
		if err := CheckContained("/root", p); err != nil {
			t.Errorf("CheckContained(%q) should be allowed, got %v", p, err)
		}
	}
}
