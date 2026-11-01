package httpui

import (
	"context"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/match"
)

// maxBrowseEntries bounds one listing. A folder picker that tries to render a
// directory with a hundred thousand children helps nobody, and the typed-path
// field is always available as the way through.
const maxBrowseEntries = 2000

type browseEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type browseResult struct {
	Path      string        `json:"path"`
	Parent    string        `json:"parent"`
	Entries   []browseEntry `json:"entries"`
	Truncated bool          `json:"truncated"`
	// Places are the starting points offered when no path is given: drive
	// letters on Windows, the home directory and the usual mount roots
	// elsewhere. Typing a path remains possible either way, because a folder
	// picker that cannot reach an unusual mount point is a dead end.
	Places []browseEntry `json:"places,omitempty"`
}

func (s *Server) handleBrowseLocal(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("path")
	if raw == "" {
		writeJSON(w, http.StatusOK, browseResult{Places: localPlaces()})
		return
	}

	dir, err := filepath.Abs(os.ExpandEnv(raw))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		writeFail(w, err)
		return
	}

	out := browseResult{
		Path: dir, Parent: parentDir(dir), Places: localPlaces(),
		Entries: []browseEntry{},
	}
	for _, de := range des {
		if !de.IsDir() {
			// A symlink to a directory reports as a link here. Resolving it is
			// a stat per entry, which is exactly what the scan rules forbid on
			// a network path; this browser is local, so one stat is affordable
			// and keeps linked media folders reachable.
			if de.Type()&os.ModeSymlink == 0 {
				continue
			}
			if fi, err := os.Stat(filepath.Join(dir, de.Name())); err != nil || !fi.IsDir() {
				continue
			}
		}
		if len(out.Entries) >= maxBrowseEntries {
			out.Truncated = true
			break
		}
		out.Entries = append(out.Entries, browseEntry{
			Name: de.Name(), Path: filepath.Join(dir, de.Name()),
		})
	}
	sortEntries(out.Entries)
	writeJSON(w, http.StatusOK, out)
}

// parentDir returns the containing directory, or "" at a root.
func parentDir(dir string) string {
	p := filepath.Dir(dir)
	if p == dir {
		return ""
	}
	return p
}

// localPlaces lists plausible starting points for the folder picker.
func localPlaces() []browseEntry {
	var out []browseEntry
	add := func(name, p string) {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			out = append(out, browseEntry{Name: name, Path: p})
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		add("Home", home)
	}
	if runtime.GOOS == "windows" {
		for c := 'A'; c <= 'Z'; c++ {
			add(string(c)+":\\", string(c)+":\\")
		}
		return out
	}
	add("/", "/")
	for _, p := range []string{"/Volumes", "/mnt", "/media", "/run/media"} {
		add(p, p)
	}
	return out
}

func sortEntries(e []browseEntry) {
	sort.Slice(e, func(i, j int) bool {
		return strings.ToLower(e[i].Name) < strings.ToLower(e[j].Name)
	})
}

// handleBrowseSMB lists shares, or the directories inside one.
//
// It opens a session per request rather than holding one open. A browser tab
// left on a picker would otherwise keep an SMB session alive indefinitely, and
// a session that has silently died is worse than one that is dialled fresh.
func (s *Server) handleBrowseSMB(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	connName := q.Get("connection")
	if connName == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "connection is required")
		return
	}
	a := s.appFor(nil)
	conn, err := a.Cfg.Connection(connName)
	if err != nil {
		writeFail(w, err)
		return
	}

	share := q.Get("share")
	if share == "" {
		shares, err := a.ListShares(r.Context(), conn)
		if err != nil {
			writeFail(w, err)
			return
		}
		out := browseResult{Entries: []browseEntry{}, Places: []browseEntry{}}
		for _, sh := range shares {
			out.Places = append(out.Places, browseEntry{Name: sh.Name, Path: sh.Name})
		}
		writeJSON(w, http.StatusOK, out)
		return
	}

	rel := match.CleanUserPath(q.Get("path"))
	if rel != "" {
		if err := core.CheckContained("/", rel); err != nil {
			writeFail(w, err)
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), s.timeouts.ListDir)
	defer cancel()

	store, err := a.OpenSMB(ctx, conn, share)
	if err != nil {
		writeFail(w, err)
		return
	}
	defer store.Close()

	des, err := store.ListDir(ctx, rel)
	if err != nil {
		writeFail(w, err)
		return
	}

	out := browseResult{Path: rel, Parent: smbParent(rel), Entries: []browseEntry{}}
	for _, de := range des {
		if de.Kind != core.KindDir {
			continue
		}
		if len(out.Entries) >= maxBrowseEntries {
			out.Truncated = true
			break
		}
		out.Entries = append(out.Entries, browseEntry{
			Name: de.Name, Path: path.Join(rel, de.Name),
		})
	}
	sortEntries(out.Entries)
	writeJSON(w, http.StatusOK, out)
}

func smbParent(rel string) string {
	if rel == "" {
		return ""
	}
	p := path.Dir(rel)
	if p == "." || p == "/" {
		return ""
	}
	return p
}
