// Package match turns a source-reported path into the key everything else
// joins on.
//
// Every path has two forms. The display path is the exact bytes the source
// reported: it is what gets written to disk and shown to the user. The match key
// is the normalized form the classifier and baseline use. Conflating the two is
// how sync tools end up re-copying a file forever, or silently overwriting one
// file with another that differs only in case.
package match

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/sean5446/smb-sync/internal/core"
)

// Normalizer produces match keys under one mapping's case policy.
//
// It is stateless and safe for concurrent use, which matters because scanning
// is a worker pool.
type Normalizer struct {
	policy core.CasePolicy
}

func New(policy core.CasePolicy) Normalizer {
	if policy == core.CaseSensitive {
		return Normalizer{policy: core.CaseSensitive}
	}
	return Normalizer{policy: core.CaseFold}
}

func (n Normalizer) Policy() core.CasePolicy { return n.policy }

// Key returns the match key for a relative display path.
//
// Both policies apply NFC normalization. macOS hands out NFD, SMB servers
// generally store NFC, and without this an accented filename copied from a Mac
// compares unequal to itself and re-syncs on every run.
func (n Normalizer) Key(display string) string {
	s := Clean(display)
	s = norm.NFC.String(s)
	if n.policy == core.CaseSensitive {
		return s
	}
	return simpleFold(s)
}

// Clean normalizes an already-"/"-separated relative path: it collapses
// repeated separators and trims leading and trailing ones.
//
// It deliberately does NOT rewrite backslashes. A backslash is a legal
// character in a POSIX filename, and a path built from directory-listing
// components is already "/"-separated. Rewriting here would corrupt a file
// genuinely named `a\b.txt` into a two-component path and make it unsyncable.
// Separator conversion belongs at the user-input boundary; see CleanUserPath.
func Clean(p string) string {
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	return strings.Trim(p, "/")
}

// CleanUserPath normalizes a path typed or pasted by a user, where a backslash
// really is meant as a separator: `Movies\Action` and `\\server\share\path`.
//
// Use it only on user input, never on a name that came from a directory
// listing.
func CleanUserPath(p string) string {
	return Clean(strings.ReplaceAll(p, "\\", "/"))
}

// simpleFold applies Unicode *simple* case folding, not full folding.
//
// This is deliberate. Full folding maps "ß" to "ss", but NTFS and SMB treat
// those as distinct filenames, so full folding would merge two files the server
// considers different. Simple folding matches the uppercase-table behavior that
// Windows and SMB actually implement.
//
// Each rune is mapped to the smallest rune in its fold orbit, which is a stable
// canonical representative.
func simpleFold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for _, r := range s {
		f := foldRune(r)
		if f != r {
			changed = true
		}
		b.WriteRune(f)
	}
	if !changed {
		return s
	}
	return b.String()
}

// foldRune returns the smallest rune equivalent to r under simple folding.
func foldRune(r rune) rune {
	if r < unicode.MaxASCII {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}
	min := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < min {
			min = f
		}
	}
	return min
}

// Collision is two or more display paths on one side that fold to the same key.
//
// Under a folding policy these cannot both be synced: picking one would
// silently overwrite the other. They are reported and skipped instead.
type Collision struct {
	MatchKey string   `json:"match_key"`
	Paths    []string `json:"paths"`
}

// Index builds a key-to-entry map and reports collisions.
//
// On collision no entry for that key is returned, so a caller cannot
// accidentally proceed with an arbitrary winner.
func Index(entries []core.Entry) (map[string]core.Entry, []Collision) {
	byKey := make(map[string]core.Entry, len(entries))
	dupes := make(map[string][]string)

	for _, e := range entries {
		prev, seen := byKey[e.MatchKey]
		if !seen {
			byKey[e.MatchKey] = e
			continue
		}
		if _, ok := dupes[e.MatchKey]; !ok {
			dupes[e.MatchKey] = []string{prev.DisplayPath}
		}
		dupes[e.MatchKey] = append(dupes[e.MatchKey], e.DisplayPath)
	}

	if len(dupes) == 0 {
		return byKey, nil
	}

	out := make([]Collision, 0, len(dupes))
	for k, paths := range dupes {
		delete(byKey, k)
		out = append(out, Collision{MatchKey: k, Paths: paths})
	}
	return byKey, out
}
