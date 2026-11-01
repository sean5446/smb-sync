// Package httpui is the browser adapter over the same application services the
// CLI calls.
//
// It is a loopback HTTP server with an embedded page: no WebView2
// redistributable on Windows, no GTK or portal on Linux, no native shell to
// sign on macOS. The whole product stays one binary that cross-compiles with
// pure Go, and the UI is a subcommand of it.
//
// No sync logic lives here. Every endpoint is a thin translation of an app
// method, so a behaviour that exists in the UI exists in the CLI and the two
// cannot drift.
package httpui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/sean5446/smb-sync/internal/app"
	"github.com/sean5446/smb-sync/internal/config"
	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/state"
)

// Options configure a server.
type Options struct {
	// Addr is the listen address. It must be loopback; Start refuses anything
	// else rather than quietly exposing a filesystem API to the network.
	Addr string
	DB   *state.DB
	Cfg  *config.File
	// Workers overrides the scanner's default when non-zero.
	Workers  int
	Timeouts core.Timeouts
}

type Server struct {
	db       *state.DB
	creds    *CredStore
	jobs     *Jobs
	workers  int
	timeouts core.Timeouts

	token   string
	origins map[string]bool
	url     string

	// cfgMu guards replacing cfg. Reads take the pointer and use it without
	// holding anything: an edit clones, mutates the clone and swaps, so a scan
	// that started a moment ago keeps the configuration it started with instead
	// of racing an edit.
	cfgMu sync.Mutex
	cfg   *config.File

	ln  net.Listener
	srv *http.Server
}

func New(opts Options) (*Server, error) {
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	t := opts.Timeouts
	if t == (core.Timeouts{}) {
		t = core.DefaultTimeouts()
	}
	return &Server{
		db: opts.DB, cfg: opts.Cfg, creds: NewCredStore(), jobs: NewJobs(),
		workers: opts.Workers, timeouts: t, token: token,
	}, nil
}

// URL is the address to open, including the one-time token.
func (s *Server) URL() string { return s.url }

// Jobs exposes the job manager, for tests.
func (s *Server) JobManager() *Jobs { return s.jobs }

// Listen binds the socket and computes the URL, without serving yet.
//
// Binding is separate from serving so the caller can print a working URL before
// any request can arrive, and so a port conflict is reported immediately rather
// than from inside a goroutine.
func (s *Server) Listen(addr string) error {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid address %q: %w", addr, err)
	}
	// This server browses the filesystem and holds SMB credentials. Binding it
	// anywhere but loopback is never what someone meant.
	if !isLoopbackName(host) {
		return fmt.Errorf("refusing to listen on %q: the UI binds to loopback only", addr)
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	s.ln = ln

	port := ln.Addr().(*net.TCPAddr).Port
	s.origins = map[string]bool{
		fmt.Sprintf("http://127.0.0.1:%d", port): true,
		fmt.Sprintf("http://localhost:%d", port): true,
		fmt.Sprintf("http://[::1]:%d", port):     true,
	}
	s.url = fmt.Sprintf("http://127.0.0.1:%d/?%s=%s", port, tokenParam, s.token)
	return nil
}

// Serve runs until the context is cancelled.
func (s *Server) Serve(ctx context.Context) error {
	if s.ln == nil {
		if err := s.Listen("127.0.0.1:0"); err != nil {
			return err
		}
	}
	s.srv = &http.Server{
		Handler: securityHeaders(s.routes()),
		// No write timeout: the event stream is a long-lived response and a
		// deadline here would sever it mid-scan. Read timeouts stay, because
		// a stalled request body has no legitimate reason to hold a connection.
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}

	errc := make(chan error, 1)
	go func() {
		err := s.srv.Serve(s.ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errc <- err
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		// Cancel running jobs first: a scan or transfer holds a mapping lock,
		// and shutting the socket without releasing it would leave the next run
		// waiting out the lock TTL for no reason.
		s.jobs.StopAll()
		sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		defer cancel()
		if err := s.srv.Shutdown(sctx); err != nil {
			// Shutdown waits for every connection that is not idle, and a
			// connection that has been opened but has never sent a request
			// never becomes idle. Browsers open those speculatively and Go's
			// own transport does too, so waiting for them means hanging on
			// Ctrl-C for no reason. Nothing can be in flight on a connection
			// that has sent nothing, so close whatever is left.
			_ = s.srv.Close()
		}
		return nil
	}
}

// shutdownGrace is how long in-flight requests get to finish before the
// remaining connections are closed outright.
const shutdownGrace = 3 * time.Second

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /assets/", s.guard(s.handleAsset))

	mux.HandleFunc("GET /api/state", s.guard(s.handleState))

	mux.HandleFunc("POST /api/connections", s.guard(s.handleConnectionSave))
	mux.HandleFunc("DELETE /api/connections/{name}", s.guard(s.handleConnectionDelete))
	mux.HandleFunc("POST /api/connections/{name}/password", s.guard(s.handlePassword))
	mux.HandleFunc("DELETE /api/connections/{name}/password", s.guard(s.handleForgetPassword))
	mux.HandleFunc("GET /api/connections/{name}/shares", s.guard(s.handleShares))

	mux.HandleFunc("POST /api/mappings", s.guard(s.handleMappingCreate))
	mux.HandleFunc("PUT /api/mappings/{id}", s.guard(s.handleMappingUpdate))
	mux.HandleFunc("DELETE /api/mappings/{id}", s.guard(s.handleMappingDelete))
	mux.HandleFunc("GET /api/mappings/{id}/baseline", s.guard(s.handleBaselineShow))
	mux.HandleFunc("GET /api/mappings/{id}/journal", s.guard(s.handleJournal))
	mux.HandleFunc("GET /api/mappings/{id}/space", s.guard(s.handleSpace))

	mux.HandleFunc("GET /api/browse/local", s.guard(s.handleBrowseLocal))
	mux.HandleFunc("GET /api/browse/smb", s.guard(s.handleBrowseSMB))

	mux.HandleFunc("GET /api/jobs", s.guard(s.handleJobList))
	mux.HandleFunc("GET /api/jobs/{id}", s.guard(s.handleJobGet))
	mux.HandleFunc("GET /api/jobs/{id}/events", s.guard(s.handleJobEvents))
	mux.HandleFunc("POST /api/jobs/{id}/cancel", s.guard(s.handleJobCancel))
	mux.HandleFunc("POST /api/jobs/{id}/confirm", s.guard(s.handleJobConfirm))

	mux.HandleFunc("POST /api/run/scan", s.guard(s.handleRunScan))
	mux.HandleFunc("POST /api/run/diff", s.guard(s.handleRunDiff))
	mux.HandleFunc("POST /api/run/plan", s.guard(s.handleRunPlan))
	mux.HandleFunc("POST /api/run/sync", s.guard(s.handleRunSync))
	mux.HandleFunc("POST /api/run/adopt", s.guard(s.handleRunAdopt))
	mux.HandleFunc("POST /api/run/recover", s.guard(s.handleRunRecover))

	mux.HandleFunc("POST /api/baseline/clear", s.guard(s.handleBaselineClear))
	mux.HandleFunc("POST /api/undo", s.guard(s.handleUndo))
	mux.HandleFunc("POST /api/resolve", s.guard(s.handleResolve))

	return mux
}

// config returns the current configuration snapshot.
func (s *Server) config() *config.File {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.cfg
}

// editConfig applies a mutation to a clone, saves it, and swaps it in.
//
// Nothing is published until the save succeeds, so a failed write leaves the
// running server on the configuration that is actually on disk.
func (s *Server) editConfig(mutate func(*config.File) error) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	next := s.cfg.Clone()
	if err := mutate(next); err != nil {
		return err
	}
	if err := next.Save(); err != nil {
		return err
	}
	s.cfg = next
	return nil
}

// appFor builds an application service bound to a sink.
//
// Each job gets its own, because App carries a single sink and two concurrent
// jobs sharing one would interleave their progress into both streams.
func (s *Server) appFor(sink events.Sink) *app.App {
	a := app.New(s.config(), s.db, s.creds)
	a.Timeouts = s.timeouts
	a.Workers = s.workers
	if sink != nil {
		a.Sink = sink
	}
	return a
}

// appForJob throttles a job's events before they reach the stream. A scan emits
// one event per entry; a browser cannot paint at that rate and does not need to.
func (s *Server) appForJob(j *Job) *app.App {
	return s.appFor(events.NewThrottle(jobSink{j}, 150*time.Millisecond))
}
