package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/platform"
)

// LocalEndpoint builds a local endpoint from a user-supplied path.
//
// It lives here rather than in an adapter because both the CLI and the UI
// create mappings, and a mapping created one way must be identical to one
// created the other. In particular the volume binding has to happen in both, or
// a mapping made in the UI would silently lose the protection that stops it
// diffing against whatever took a disconnected drive's mount point.
func LocalEndpoint(root string) (core.Endpoint, error) {
	// An empty path would resolve to the process's working directory and stat
	// fine as a directory, silently pointing a mapping at wherever syncctl was
	// started. With delete propagation on, that deletes files nobody pointed at.
	//
	// Expansion is checked as well as the raw value: an unset variable expands
	// to nothing, so "$BACKUP_ROOT" with no such variable arrives at Abs as the
	// empty string and lands on the working directory by the same route.
	if strings.TrimSpace(root) == "" {
		return core.Endpoint{}, fmt.Errorf("no local folder given")
	}
	expanded := os.ExpandEnv(root)
	if strings.TrimSpace(expanded) == "" {
		return core.Endpoint{}, fmt.Errorf("%s expands to an empty path", root)
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return core.Endpoint{}, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return core.Endpoint{}, err
	}
	if !fi.IsDir() {
		return core.Endpoint{}, fmt.Errorf("%s is not a directory", abs)
	}
	// A volume we cannot identify is recorded as empty, which VerifyVolume
	// treats as "unchecked" rather than "matches".
	vol, _ := platform.VolumeID(abs)
	return core.Endpoint{Kind: core.EndpointLocal, Root: abs, VolumeID: vol}, nil
}

// DescribeEndpoint renders an endpoint for display.
func DescribeEndpoint(ep core.Endpoint) string {
	if ep.Kind == core.EndpointLocal {
		return ep.Root
	}
	s := "smb://" + ep.Connection + "/" + ep.Share
	if ep.Subpath != "" {
		s += "/" + ep.Subpath
	}
	return s
}
