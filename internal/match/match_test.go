package match

import (
	"errors"
	"testing"

	"github.com/sean5446/smb-sync/internal/core"
)

func TestKeyFolding(t *testing.T) {
	fold := New(core.CaseFold)
	sens := New(core.CaseSensitive)

	same := [][2]string{
		{"Movies/A.mkv", "movies/a.mkv"},
		{"MOVIES/A.MKV", "Movies/a.mkv"},
		{"/Movies/A.mkv", "Movies/A.mkv"}, // leading slash trimmed
		{"Movies//A.mkv", "Movies/A.mkv"}, // doubled separators
	}
	for _, p := range same {
		if fold.Key(p[0]) != fold.Key(p[1]) {
			t.Errorf("fold: %q and %q should share a key, got %q vs %q",
				p[0], p[1], fold.Key(p[0]), fold.Key(p[1]))
		}
	}

	if sens.Key("Movies/A.mkv") == sens.Key("movies/a.mkv") {
		t.Error("sensitive policy must distinguish case")
	}
	// Slash cleanup still applies under the sensitive policy.
	if sens.Key("Movies//A.mkv") != sens.Key("Movies/A.mkv") {
		t.Error("sensitive policy must still collapse repeated separators")
	}
}

func TestKeyNFCNormalization(t *testing.T) {
	// "é" as a single codepoint (NFC, what SMB usually stores) versus "e" plus a
	// combining acute (NFD, what macOS hands out). Without normalization these
	// compare unequal and the file re-syncs forever.
	nfc := "Caf\u00e9.mkv"
	nfd := "Cafe\u0301.mkv"
	if nfc == nfd {
		t.Fatal("test inputs are already identical; nothing is being tested")
	}
	for _, policy := range []core.CasePolicy{core.CaseFold, core.CaseSensitive} {
		n := New(policy)
		if n.Key(nfc) != n.Key(nfd) {
			t.Errorf("%s: NFC and NFD forms must share a key", policy)
		}
	}
}

// Simple folding, not full folding: NTFS and SMB treat "ß" and "ss" as distinct
// files, so merging them would be a data-loss bug.
func TestKeyUsesSimpleFoldingNotFull(t *testing.T) {
	n := New(core.CaseFold)
	if n.Key("stra\u00dfe.txt") == n.Key("strasse.txt") {
		t.Error(`"ß" and "ss" must not fold together; NTFS treats them as different files`)
	}
	// Simple folding still handles the Kelvin sign, which folds to "k".
	if n.Key("\u212A.txt") != n.Key("k.txt") {
		t.Error("Kelvin sign should simple-fold to k")
	}
}

func TestIndexReportsCollisionsAndWithholdsBoth(t *testing.T) {
	n := New(core.CaseFold)
	mk := func(p string) core.Entry {
		return core.Entry{MatchKey: n.Key(p), DisplayPath: p, Kind: core.KindFile}
	}
	entries := []core.Entry{mk("Movies/A.mkv"), mk("Movies/a.mkv"), mk("Movies/B.mkv")}

	byKey, collisions := Index(entries)

	if len(collisions) != 1 {
		t.Fatalf("want 1 collision, got %d", len(collisions))
	}
	if len(collisions[0].Paths) != 2 {
		t.Errorf("want both colliding paths reported, got %v", collisions[0].Paths)
	}
	if _, ok := byKey[n.Key("Movies/A.mkv")]; ok {
		t.Error("a colliding key must not resolve to an arbitrary winner")
	}
	if _, ok := byKey[n.Key("Movies/B.mkv")]; !ok {
		t.Error("non-colliding entries must survive")
	}
}

func TestValidateRelPathRejectsEscapes(t *testing.T) {
	bad := []string{
		"../etc/passwd",
		"a/../../b",
		"/absolute/path",
		"C:/Windows/System32",
		"a/b\x00c",
		"",
		".",
	}
	for _, p := range bad {
		if err := ValidateRelPath(p, TargetPOSIX); err == nil {
			t.Errorf("expected %q to be rejected", p)
		} else if !errors.Is(err, core.ErrUnsafePath) {
			t.Errorf("%q: error should wrap ErrUnsafePath, got %v", p, err)
		}
	}
}

func TestValidateRelPathWindowsRules(t *testing.T) {
	// Rejected only when the destination is Windows.
	windowsOnly := []string{
		"Movies/CON",       // reserved device name
		"Movies/nul.txt",   // reserved even with an extension
		"Movies/COM1.mkv",  //
		"Movies/report.",   // trailing dot: Windows strips it
		"Movies/report ",   // trailing space: likewise
		"Movies/a:stream",  // alternate data stream
		"Movies/what?.mkv", // forbidden character
	}
	for _, p := range windowsOnly {
		if err := ValidateRelPath(p, TargetWindows); err == nil {
			t.Errorf("expected %q to be rejected for a Windows target", p)
		}
		if err := ValidateRelPath(p, TargetPOSIX); err != nil {
			t.Errorf("%q is legal on POSIX and must be accepted there, got %v", p, err)
		}
	}

	good := []string{"Movies/A.mkv", "Movies/Sub Dir/file.txt", "a/b/c", "Movies/COMIC.mkv", "Movies/CONtact.mkv"}
	for _, p := range good {
		if err := ValidateRelPath(p, TargetWindows); err != nil {
			t.Errorf("%q should be accepted on Windows, got %v", p, err)
		}
	}
}

func TestContains(t *testing.T) {
	cases := []struct {
		root, child string
		want        bool
	}{
		{"Movies", "Movies/a.mkv", true},
		{"Movies", "Movies", true},
		{"Movies", "MoviesOther/a.mkv", false}, // prefix but not a path prefix
		{"Movies", "Other/a.mkv", false},
		{"", "anything", true},
	}
	for _, c := range cases {
		if got := Contains(c.root, c.child); got != c.want {
			t.Errorf("Contains(%q,%q) = %v, want %v", c.root, c.child, got, c.want)
		}
	}
}

// A directory-entry name is one component. A server returning "a/b" as a single
// name is attempting path injection, and it must be caught before the name is
// joined into a relative path, because afterwards it looks entirely ordinary.
func TestValidateNameRejectsSeparators(t *testing.T) {
	bad := []string{"a/b", "..", ".", "", "a\x00b", "/", "../x"}
	for _, n := range bad {
		if err := ValidateName(n, TargetPOSIX); err == nil {
			t.Errorf("name %q should be rejected", n)
		}
	}
	for _, n := range []string{"a.mkv", "Sub Dir", "Movies", "weird name (2024)"} {
		if err := ValidateName(n, TargetPOSIX); err != nil {
			t.Errorf("name %q should be accepted, got %v", n, err)
		}
	}
	// A backslash is a separator on Windows but an ordinary filename character
	// on POSIX, so this case is target-dependent rather than universally bad.
	if err := ValidateName(`a\b`, TargetWindows); err == nil {
		t.Error("a backslash in a name must be rejected for a Windows destination")
	}
	// Windows component rules still apply to a bare name.
	if err := ValidateName("CON", TargetWindows); err == nil {
		t.Error("reserved device name should be rejected on Windows")
	}
}

// A backslash is a legal character in a POSIX filename. Treating it as a
// separator would corrupt such a name into a path and make the file permanently
// unsyncable. Separator conversion belongs at the user-input boundary only.
func TestBackslashIsALegalPOSIXFilenameCharacter(t *testing.T) {
	const name = `Caf\xc3\xa9.txt`

	if err := ValidateName(name, TargetPOSIX); err != nil {
		t.Errorf("a POSIX filename containing a backslash must be accepted, got %v", err)
	}
	// On Windows a backslash really is a separator, so it is not a legal name.
	if err := ValidateName(name, TargetWindows); err == nil {
		t.Error("a backslash in a name must be rejected for a Windows destination")
	}

	if got := Clean("Movies/" + name); got != "Movies/"+name {
		t.Errorf("Clean must preserve backslashes in a listing-derived path, got %q", got)
	}

	n := New(core.CaseFold)
	if k := n.Key("Movies/" + name); k != "movies/"+strings_ToLower(name) {
		t.Errorf("key should fold case but keep the backslash, got %q", k)
	}

	// User input is different: there a backslash is meant as a separator.
	if got := CleanUserPath(`Movies\Action`); got != "Movies/Action" {
		t.Errorf("CleanUserPath should convert separators, got %q", got)
	}
}

func strings_ToLower(s string) string {
	out := []rune(s)
	for i, r := range out {
		if r >= 'A' && r <= 'Z' {
			out[i] = r + 32
		}
	}
	return string(out)
}

func TestValidateRelPathKeepsBackslashPathsIntactOnPOSIX(t *testing.T) {
	p := `Movies/Caf\xc3\xa9.txt`
	if err := ValidateRelPath(p, TargetPOSIX); err != nil {
		t.Errorf("POSIX path with a backslash should be valid, got %v", err)
	}
	// It must still not be readable as an escape out of the root.
	if err := ValidateRelPath(`Movies\..\..\etc`, TargetPOSIX); err != nil {
		t.Errorf("on POSIX this is one odd filename, not an escape, got %v", err)
	}
	if err := ValidateRelPath(`Movies\..\..\etc`, TargetWindows); err == nil {
		t.Error("on Windows that same string IS an escape and must be rejected")
	}
}
