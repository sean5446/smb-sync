//go:build windows

package platform

import "strings"

// fixLongPath adds the \\?\ prefix so paths beyond 260 characters work.
//
// A media library nests deeply enough to hit the limit, and the failure mode
// without this is a copy that works everywhere except the deepest folders.
func fixLongPath(path string) string {
	if strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) {
		return path
	}
	if len(path) < 248 {
		return path
	}
	if strings.HasPrefix(path, `\\`) {
		// UNC: \\server\share -> \\?\UNC\server\share
		return `\\?\UNC\` + path[2:]
	}
	return `\\?\` + path
}
