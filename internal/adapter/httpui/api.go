package httpui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/sean5446/smb-sync/internal/app"
	"github.com/sean5446/smb-sync/internal/buildinfo"
	"github.com/sean5446/smb-sync/internal/config"
	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/diff"
	"github.com/sean5446/smb-sync/internal/match"
	"github.com/sean5446/smb-sync/internal/smb"
	"github.com/sean5446/smb-sync/internal/state"
)

//go:embed web
var webFS embed.FS

// handleIndex serves the page and performs the one-time token handoff.
//
// The token arrives once in the query string, moves into a strict same-site
// cookie, and the browser is redirected to a clean URL. After that the token is
// not in the address bar, not in history, and not in any Referer, so pasting
// the current URL to someone hands them nothing.
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if !s.checkOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	if t := r.URL.Query().Get(tokenParam); t != "" && s.tokenEquals(t) {
		http.SetCookie(w, &http.Cookie{
			Name: cookieName, Value: s.token, Path: "/",
			HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !s.authorized(r) {
		http.Error(w,
			"This page needs the link syncctl printed when it started.\n"+
				"Copy that URL, including the token, into the address bar.",
			http.StatusUnauthorized)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.serveAsset(w, r, "index.html")
}

func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := path.Base(r.URL.Path)
	s.serveAsset(w, r, name)
}

func (s *Server) serveAsset(w http.ResponseWriter, r *http.Request, name string) {
	data, err := fs.ReadFile(webFS, "web/"+name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// These files live inside the binary, so an upgrade changes them without
	// changing their URL. Caching them means a new version of syncctl serves a
	// new API to an old page, which is a confusing way to fail. They are a few
	// kilobytes off loopback; there is nothing to save by caching them.
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case strings.HasSuffix(name, ".html"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case strings.HasSuffix(name, ".js"):
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case strings.HasSuffix(name, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	}
	_, _ = w.Write(data)
}

// connectionView never carries a password, only whether one is held.
type connectionView struct {
	core.Connection
	HasPassword bool   `json:"has_password"`
	Address     string `json:"address"`
}

type mappingView struct {
	core.Mapping
	LocalLabel    string `json:"local_label"`
	RemoteLabel   string `json:"remote_label"`
	BaselineCount int    `json:"baseline_count"`
	LockedBy      string `json:"locked_by,omitempty"`
	ActiveJob     string `json:"active_job,omitempty"`
}

type stateView struct {
	ConfigPath string `json:"config_path"`
	DBPath     string `json:"db_path"`
	// Build names the code this binary was made from. The page is compiled
	// into the binary, so an old syncctl serves an old page and reloading the
	// browser cannot fix it. Showing the revision is what makes "the feature
	// is missing" distinguishable from "this binary predates the feature".
	Build       string           `json:"build"`
	BuildDetail string           `json:"build_detail"`
	Connections []connectionView `json:"connections"`
	Mappings    []mappingView    `json:"mappings"`
	Jobs        []JobView        `json:"jobs"`
}

// handleState is everything the page needs for a full render, in one request.
//
// A reload must restore the whole view including any job still running, so the
// job list is part of this rather than a separate call the client might skip.
func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	// Empty lists are emitted as [], never null. A nil slice marshals to null,
	// and a client that has to tell "no connections" from "the field is
	// missing" will eventually get it wrong in one place and not the other.
	build := buildinfo.Read()
	out := stateView{
		ConfigPath:  cfg.Path(),
		Build:       build.Short(),
		BuildDetail: build.Long(),
		Jobs:        s.jobs.List(),
		Connections: []connectionView{},
		Mappings:    []mappingView{},
	}
	if s.db != nil {
		out.DBPath = s.db.Path()
	}

	for _, c := range cfg.Connections {
		out.Connections = append(out.Connections, connectionView{
			Connection: c, HasPassword: s.creds.Has(c.Name), Address: c.Address(),
		})
	}
	for _, m := range cfg.Mappings {
		v := mappingView{
			Mapping:     m,
			LocalLabel:  app.DescribeEndpoint(m.Local),
			RemoteLabel: app.DescribeEndpoint(m.Remote),
		}
		if s.db != nil {
			v.BaselineCount, _ = s.db.BaselineCount(r.Context(), m.ID)
			if job, _, _, held := s.db.LockHolder(r.Context(), m.ID); held {
				v.LockedBy = job
			}
		}
		if j, ok := s.jobs.Active(m.ID); ok {
			v.ActiveJob = j.ID
		}
		out.Mappings = append(out.Mappings, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleConnectionSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name      string `json:"name"`
		Host      string `json:"host"`
		Port      int    `json:"port"`
		Username  string `json:"username"`
		Domain    string `json:"domain"`
		Anonymous bool   `json:"anonymous"`
		Password  string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Name == "" || in.Host == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "name and host are required")
		return
	}
	conn := core.Connection{
		Name: in.Name, Host: in.Host, Port: in.Port,
		Username: in.Username, Domain: in.Domain, Anonymous: in.Anonymous,
	}
	if err := s.editConfig(func(f *config.File) error { return f.AddConnection(conn) }); err != nil {
		writeFail(w, err)
		return
	}
	// The password goes to the in-memory store and never to the config file,
	// which is why it is accepted on the same request rather than written here.
	if in.Password != "" {
		s.creds.Set(in.Name, in.Password)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleConnectionDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	inUse := s.config().MappingsUsing(name)
	if len(inUse) > 0 && r.URL.Query().Get("force") != "1" {
		ids := make([]string, 0, len(inUse))
		for _, m := range inUse {
			ids = append(ids, strconv.Itoa(m.ID))
		}
		writeErr(w, http.StatusConflict, "in_use",
			"mappings "+strings.Join(ids, ", ")+" use this connection")
		return
	}
	if err := s.editConfig(func(f *config.File) error { return f.RemoveConnection(name) }); err != nil {
		writeFail(w, err)
		return
	}
	s.creds.Forget(name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Password == "" {
		writeErr(w, http.StatusBadRequest, "bad_request", "password is empty")
		return
	}
	s.creds.Set(r.PathValue("name"), in.Password)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleForgetPassword(w http.ResponseWriter, r *http.Request) {
	s.creds.Forget(r.PathValue("name"))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleShares(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	a := s.appFor(nil)
	shares, err := a.TestConnection(r.Context(), name)
	if err != nil {
		writeFail(w, err)
		return
	}
	if shares == nil {
		shares = []smb.ShareInfo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"shares": shares})
}

// mappingInput is the shape the editor posts. Endpoints are described by what
// the user chose, not by the internal Endpoint struct, so the server resolves
// the volume id rather than trusting a value from the page.
type mappingInput struct {
	Name             string   `json:"name"`
	LocalRoot        string   `json:"local_root"`
	RemoteKind       string   `json:"remote_kind"`
	RemoteRoot       string   `json:"remote_root"`
	Connection       string   `json:"connection"`
	Share            string   `json:"share"`
	Subpath          string   `json:"subpath"`
	CasePolicy       string   `json:"case_policy"`
	Excludes         []string `json:"excludes"`
	PropagateDeletes bool     `json:"propagate_deletes"`
	FollowSymlinks   bool     `json:"follow_symlinks"`
	Enabled          bool     `json:"enabled"`
}

func (s *Server) buildMapping(in mappingInput) (core.Mapping, error) {
	if strings.TrimSpace(in.LocalRoot) == "" {
		return core.Mapping{}, errBadRequest("local_root is required")
	}
	localEP, err := app.LocalEndpoint(in.LocalRoot)
	if err != nil {
		return core.Mapping{}, err
	}

	var remoteEP core.Endpoint
	switch in.RemoteKind {
	case "local":
		if strings.TrimSpace(in.RemoteRoot) == "" {
			return core.Mapping{}, errBadRequest("remote_root is required for a local far side")
		}
		remoteEP, err = app.LocalEndpoint(in.RemoteRoot)
		if err != nil {
			return core.Mapping{}, err
		}
	case "smb", "":
		if in.Connection == "" || in.Share == "" {
			return core.Mapping{}, errBadRequest("an SMB far side needs a connection and a share")
		}
		if _, err := s.config().Connection(in.Connection); err != nil {
			return core.Mapping{}, err
		}
		remoteEP = core.Endpoint{
			Kind: core.EndpointSMB, Connection: in.Connection,
			Share: in.Share, Subpath: match.CleanUserPath(in.Subpath),
		}
	default:
		return core.Mapping{}, errBadRequest("remote_kind must be smb or local")
	}

	policy := core.CasePolicy(in.CasePolicy)
	if policy != core.CaseSensitive {
		policy = core.CaseFold
	}
	name := in.Name
	if name == "" {
		if name = in.Share; name == "" {
			name = "local-local"
		}
	}
	return core.Mapping{
		Name: name, Local: localEP, Remote: remoteEP, CasePolicy: policy,
		Excludes: in.Excludes, PropagateDeletes: in.PropagateDeletes,
		FollowSymlinks: in.FollowSymlinks, Enabled: true,
	}, nil
}

func (s *Server) handleMappingCreate(w http.ResponseWriter, r *http.Request) {
	var in mappingInput
	if !decode(w, r, &in) {
		return
	}
	m, err := s.buildMapping(in)
	if err != nil {
		writeFail(w, err)
		return
	}
	var saved core.Mapping
	err = s.editConfig(func(f *config.File) error {
		var e error
		saved, e = f.AddMapping(m)
		return e
	})
	if err != nil {
		writeFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleMappingUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "bad mapping id")
		return
	}
	var in mappingInput
	if !decode(w, r, &in) {
		return
	}
	m, err := s.buildMapping(in)
	if err != nil {
		writeFail(w, err)
		return
	}
	m.ID = id
	m.Enabled = in.Enabled
	if err := s.editConfig(func(f *config.File) error { return f.UpdateMapping(m) }); err != nil {
		writeFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) handleMappingDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "bad mapping id")
		return
	}
	if j, ok := s.jobs.Active(id); ok {
		writeJSON(w, http.StatusConflict, apiError{
			Code: "busy", Message: "a job is running on this mapping", JobID: j.ID})
		return
	}
	if err := s.editConfig(func(f *config.File) error { return f.RemoveMapping(id) }); err != nil {
		writeFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleBaselineShow(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "bad mapping id")
		return
	}
	count, err := s.db.BaselineCount(r.Context(), id)
	if err != nil {
		writeFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mapping_id": id, "count": count})
}

func (s *Server) handleBaselineClear(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MappingID int `json:"mapping_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := s.db.ClearBaseline(r.Context(), in.MappingID); err != nil {
		writeFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleJournal(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "bad mapping id")
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}
	rows, err := s.db.ListJournal(r.Context(), id, limit)
	if err != nil {
		writeFail(w, err)
		return
	}
	if rows == nil {
		rows = []state.JournalEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": rows})
}

func (s *Server) handleSpace(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "bad mapping id")
		return
	}
	total, free, err := s.appFor(nil).RemoteFreeSpace(r.Context(), id)
	if err != nil {
		writeFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "free": free})
}

func (s *Server) handleUndo(w http.ResponseWriter, r *http.Request) {
	var in struct {
		JournalID int64 `json:"journal_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	entry, err := s.appFor(nil).Undo(r.Context(), in.JournalID)
	if err != nil {
		writeFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

// handleResolve records a conflict decision.
//
// It re-scans the containing folder rather than trusting sizes and times the
// page is holding, because a resolution is only valid for the exact state it
// was made against. A stale record would be applied to a file that has since
// changed, which is the one thing conflict resolution must never do.
func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MappingID  int    `json:"mapping_id"`
		Path       string `json:"path"`
		Resolution string `json:"resolution"`
	}
	if !decode(w, r, &in) {
		return
	}
	res := core.Resolution(in.Resolution)
	switch res {
	case core.ResolvePreferLocal, core.ResolvePreferRemote, core.ResolveSkip:
	default:
		writeErr(w, http.StatusBadRequest, "bad_request",
			"resolution must be prefer_local, prefer_remote, or skip")
		return
	}

	a := s.appFor(nil)
	m, err := a.Cfg.Mapping(in.MappingID)
	if err != nil {
		writeFail(w, err)
		return
	}
	parent := path.Dir(match.CleanUserPath(in.Path))
	if parent == "." || parent == "/" {
		parent = ""
	}
	_, d, err := a.Diff(r.Context(), in.MappingID, parent, diff.Options{IncludeSame: true})
	if err != nil {
		writeFail(w, err)
		return
	}
	key := match.New(m.Policy()).Key(in.Path)
	for i := range d.Rows {
		if d.Rows[i].MatchKey != key {
			continue
		}
		rec := core.NewResolutionRecord(key, res, d.Rows[i].Local, d.Rows[i].Remote)
		if err := s.db.PutResolution(r.Context(), in.MappingID, rec); err != nil {
			writeFail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rec)
		return
	}
	writeErr(w, http.StatusNotFound, "not_found", "no such path in mapping")
}
