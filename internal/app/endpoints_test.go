package app

import "testing"

// An empty path resolves to the process's working directory, and a mapping
// aimed there — with delete propagation on — deletes files nobody pointed at.
func TestLocalEndpointRejectsAnEmptyRoot(t *testing.T) {
	for _, root := range []string{"", "   "} {
		if _, err := LocalEndpoint(root); err == nil {
			t.Errorf("LocalEndpoint(%q): no error; an empty path must not resolve to the working directory", root)
		}
	}
}
