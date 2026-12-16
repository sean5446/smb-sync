package buildinfo

import (
	"strings"
	"testing"
	"time"
)

func TestShortNamesTheCodeAndWhenItIsFrom(t *testing.T) {
	i := Info{
		Version:   "v1.2.0",
		Revision:  "bbb57f0a1b2c3d4e5f60718293a4b5c6d7e8f901",
		Committed: time.Date(2026, 12, 15, 22, 33, 1, 0, time.Local),
	}
	if got, want := i.Short(), "v1.2.0 · bbb57f0 · 2026-12-15"; got != want {
		t.Errorf("Short() = %q, want %q", got, want)
	}
}

// An untagged build is the common case and still has to be useful: the
// revision alone is what someone compares against their checkout.
func TestShortWorksWithoutAVersion(t *testing.T) {
	i := Info{
		Revision:  "bbb57f0a1b2c3d4e5f60718293a4b5c6d7e8f901",
		Committed: time.Date(2026, 12, 15, 0, 0, 0, 0, time.Local),
	}
	if got, want := i.Short(), "bbb57f0 · 2026-12-15"; got != want {
		t.Errorf("Short() = %q, want %q", got, want)
	}
}

// A revision stops identifying the build the moment the tree is dirty, so the
// line has to say so rather than quietly name a commit the binary is not.
func TestShortFlagsAModifiedTree(t *testing.T) {
	i := Info{Revision: "bbb57f0a1b2c3d4e", Modified: true}
	if got := i.Short(); !strings.Contains(got, "(modified)") {
		t.Errorf("Short() = %q, want it to flag the dirty tree", got)
	}
}

// go run, test binaries and -buildvcs=false all land here. Saying so is the
// point; inventing a version would defeat the package.
func TestShortAdmitsWhenItKnowsNothing(t *testing.T) {
	if got, want := (Info{}).Short(), "built without version information"; got != want {
		t.Errorf("Short() = %q, want %q", got, want)
	}
}

func TestShortRevisionAbbreviatesLikeGit(t *testing.T) {
	if got, want := (Info{Revision: "bbb57f0a1b2c"}).ShortRevision(), "bbb57f0"; got != want {
		t.Errorf("ShortRevision() = %q, want %q", got, want)
	}
	// Already short, or absent: leave it be rather than slice out of range.
	if got, want := (Info{Revision: "bbb"}).ShortRevision(), "bbb"; got != want {
		t.Errorf("ShortRevision() = %q, want %q", got, want)
	}
	if got := (Info{}).ShortRevision(); got != "" {
		t.Errorf("ShortRevision() = %q, want empty", got)
	}
}

func TestLongCarriesTheWholeRevisionAndThePlatform(t *testing.T) {
	i := Info{Revision: "bbb57f0a1b2c3d4e5f60718293a4b5c6d7e8f901", Go: "go1.27.5", OS: "darwin", Arch: "arm64"}
	got := i.Long()
	for _, want := range []string{i.Revision, "go1.27.5", "darwin/arm64"} {
		if !strings.Contains(got, want) {
			t.Errorf("Long() = %q, want it to contain %q", got, want)
		}
	}
}

// Read runs in a test binary, which carries no VCS stamps, so this asserts
// only what is true everywhere: it reports rather than panics, and the fields
// the runtime always knows are filled in.
func TestReadAlwaysReportsTheToolchainAndPlatform(t *testing.T) {
	i := Read()
	if i.Go == "" || i.OS == "" || i.Arch == "" {
		t.Errorf("Read() = %+v, want the toolchain and platform filled in", i)
	}
	if i.Short() == "" {
		t.Error("Short() is empty; it must always say something")
	}
}
