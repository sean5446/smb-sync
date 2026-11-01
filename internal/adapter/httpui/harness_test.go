package httpui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sean5446/smb-sync/internal/app"
	"github.com/sean5446/smb-sync/internal/config"
	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/state"
)

// fixture is a running server over two local directories.
//
// Local-to-local is a first-class mapping kind, which means the whole HTTP
// surface can be exercised end to end with no server, no credentials, and no
// network: these tests run anywhere, including CI.
type fixture struct {
	t      *testing.T
	srv    *Server
	client *http.Client
	base   string
	localA string
	localB string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	b := filepath.Join(dir, "b")
	for _, d := range []string{a, b} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	db, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	cfg, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	epA, err := app.LocalEndpoint(a)
	if err != nil {
		t.Fatal(err)
	}
	epB, err := app.LocalEndpoint(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.AddMapping(core.Mapping{Name: "test", Local: epA, Remote: epB}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.AddConnection(core.Connection{Name: "nas", Host: "203.0.113.1", Username: "u"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	srv, err := New(Options{DB: db, Cfg: cfg})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Listen("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("server did not shut down")
		}
	})

	jar, _ := cookiejar.New(nil)
	u, _ := url.Parse(srv.URL())
	return &fixture{
		t: t, srv: srv, localA: a, localB: b,
		client: &http.Client{Jar: jar, Timeout: 30 * time.Second},
		base:   "http://" + u.Host,
	}
}

// login performs the one-time token handoff the way a browser would.
func (f *fixture) login() {
	f.t.Helper()
	res, err := f.client.Get(f.srv.URL())
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		f.t.Fatalf("login: got %d", res.StatusCode)
	}
}

func (f *fixture) do(method, path string, body any) (*http.Response, []byte) {
	f.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		r = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, f.base+path, r)
	if err != nil {
		f.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := f.client.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res, data
}

func (f *fixture) json(method, path string, body any, out any) *http.Response {
	f.t.Helper()
	res, data := f.do(method, path, body)
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			f.t.Fatalf("%s %s: decoding %q: %v", method, path, data, err)
		}
	}
	return res
}

func (f *fixture) write(dir, name, content string) {
	f.t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// awaitJob polls a job until it leaves the running state.
func (f *fixture) awaitJob(id string, want JobState) JobView {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var j JobView
	for time.Now().Before(deadline) {
		f.json("GET", "/api/jobs/"+id, nil, &j)
		if j.State == want {
			return j
		}
		if j.State.terminal() && j.State != want {
			f.t.Fatalf("job %s reached %s, wanted %s (%s)", id, j.State, want, j.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("job %s stuck in %s, wanted %s", id, j.State, want)
	return j
}
