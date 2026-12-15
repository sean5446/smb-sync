package app

import (
	"path/filepath"
	"testing"
)

// An empty path resolves to the process's working directory, and a mapping
// aimed there — with delete propagation on — deletes files nobody pointed at.
func TestLocalEndpointRejectsAnEmptyRoot(t *testing.T) {
	for _, root := range []string{"", "   "} {
		if _, err := LocalEndpoint(root); err == nil {
			t.Errorf("LocalEndpoint(%q): no error; an empty path must not resolve to the working directory", root)
		}
	}
}

// Checking the raw value is not enough: an unset variable expands to nothing
// and reaches filepath.Abs looking exactly like the empty string, so it lands
// on the working directory by the same route.
func TestLocalEndpointRejectsAVariableThatExpandsToNothing(t *testing.T) {
	for _, root := range []string{"$SMBSYNC_NOT_SET_ANYWHERE", "${SMBSYNC_NOT_SET_ANYWHERE}"} {
		if _, err := LocalEndpoint(root); err == nil {
			t.Errorf("LocalEndpoint(%q): no error; an unset variable must not resolve to the working directory", root)
		}
	}
}

// Expansion itself still has to work, or the check above would be a cure worse
// than the disease.
func TestLocalEndpointExpandsASetVariable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SMBSYNC_TEST_ROOT", dir)

	ep, err := LocalEndpoint("$SMBSYNC_TEST_ROOT")
	if err != nil {
		t.Fatalf("LocalEndpoint: %v", err)
	}
	want, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ep.Root != want {
		t.Errorf("Root = %q, want %q", ep.Root, want)
	}
}
