// Package buildinfo answers one question: is this binary the code I think it
// is?
//
// The web UI is compiled into the binary with go:embed, so a stale syncctl
// serves a stale page, and no amount of reloading the browser changes that.
// Nothing on screen contradicted it, which made "the feature is missing" and
// "the binary predates the feature" look identical. The revision below is the
// difference between those two, and it costs one line of the header.
//
// Everything here is read from the build itself. Nothing is passed in at
// startup, because a stamp a caller can set is a stamp that can be wrong.
package buildinfo

import (
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

// Version is the release name, and is set only at link time:
//
//	go build -ldflags "-X github.com/sean5446/smb-sync/internal/buildinfo.Version=v1.2.0"
//
// A plain `go build` leaves it empty. That is the honest result rather than a
// gap to paper over: an untagged build has no version, and claiming one would
// defeat the purpose of the package.
var Version string

// Info is what the build knows about itself.
type Info struct {
	// Version is the release name, empty unless one was linked in.
	Version string
	// Revision is the full commit the binary was built from, empty if the
	// build had no version control to read.
	Revision string
	// Committed is when that commit was made. It is deliberately the commit
	// time and not the build time: the question is which code is running, and
	// a build time tells you only when someone last typed `go build`.
	Committed time.Time
	// Modified records that the tree had uncommitted changes, which makes
	// Revision a description of the build rather than an identifier for it.
	Modified bool

	Go   string
	OS   string
	Arch string
}

// Read reports what this binary was built from.
//
// Build settings are absent in a few ordinary cases — `go run`, a test binary,
// a build with -buildvcs=false, a source tree that is not a checkout — and
// absent is a real answer here, reported as an empty Revision rather than
// guessed at.
func Read() Info {
	i := Info{
		Version: Version,
		Go:      runtime.Version(),
		OS:      runtime.GOOS,
		Arch:    runtime.GOARCH,
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return i
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			i.Revision = s.Value
		case "vcs.time":
			if t, err := time.Parse(time.RFC3339, s.Value); err == nil {
				i.Committed = t
			}
		case "vcs.modified":
			i.Modified = s.Value == "true"
		}
	}
	// Main.Version is only worth reading when there is no revision. A build
	// from a checkout puts a pseudo-version there — v0.0.0-20261216033301-
	// bbb57f00b069+dirty — which is the revision and the commit time again,
	// spelled so as to be unreadable, next to the plain versions of both.
	if i.Version == "" && i.Revision == "" &&
		bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		i.Version = bi.Main.Version
	}
	return i
}

// Short is the one line worth putting in a header or a status line. It names
// the code and when it is from, which is what someone comparing a running
// binary against a checkout needs:
//
//	v1.2.0 · bbb57f0 · 2026-12-15
//	bbb57f0 (modified) · 2026-12-15
//	built without version information
func (i Info) Short() string {
	var parts []string
	if i.Version != "" {
		parts = append(parts, i.Version)
	}
	if rev := i.ShortRevision(); rev != "" {
		if i.Modified {
			rev += " (modified)"
		}
		parts = append(parts, rev)
	}
	if !i.Committed.IsZero() {
		parts = append(parts, i.Committed.Local().Format("2006-01-02"))
	}
	if len(parts) == 0 {
		return "built without version information"
	}
	return strings.Join(parts, " · ")
}

// ShortRevision is the revision abbreviated the way git abbreviates it.
func (i Info) ShortRevision() string {
	if len(i.Revision) > 7 {
		return i.Revision[:7]
	}
	return i.Revision
}

// Long adds the things that matter only once something is actually wrong: the
// whole revision, the toolchain, and the platform the binary was built for.
func (i Info) Long() string {
	parts := []string{i.Short()}
	if i.Revision != "" && i.Revision != i.ShortRevision() {
		parts = append(parts, i.Revision)
	}
	return strings.Join(append(parts, i.Go, i.OS+"/"+i.Arch), "\n")
}
