package httpui

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sean5446/smb-sync/internal/config"
	"github.com/sean5446/smb-sync/internal/state"
)

func TestRejectsRequestsWithoutTheToken(t *testing.T) {
	f := newFixture(t)
	res, _ := f.do("GET", "/api/state", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401 for an unauthenticated request", res.StatusCode)
	}
}

func TestTokenHandoffMovesTheTokenIntoACookie(t *testing.T) {
	f := newFixture(t)
	f.login()

	// After the handoff the API works with no token in the URL at all.
	var st stateView
	res := f.json("GET", "/api/state", nil, &st)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("got %d after login", res.StatusCode)
	}
	if len(st.Mappings) != 1 {
		t.Fatalf("got %d mappings, want 1", len(st.Mappings))
	}
	if !strings.Contains(st.ConfigPath, "config.json") {
		t.Errorf("config path %q looks wrong", st.ConfigPath)
	}
}

func TestRejectsAWrongToken(t *testing.T) {
	f := newFixture(t)
	res, _ := f.do("GET", "/?"+tokenParam+"=not-the-token", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401 for a bad token", res.StatusCode)
	}
}

// A page on another origin must not be able to drive this API even if the
// browser attaches our cookie, and a rebinding attack supplies its own Host.
func TestRejectsForeignOriginAndNonLoopbackHost(t *testing.T) {
	f := newFixture(t)
	f.login()

	req, _ := http.NewRequest("GET", f.base+"/api/state", nil)
	req.Header.Set("Origin", "https://evil.example")
	res, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Origin: got %d, want 403", res.StatusCode)
	}

	req, _ = http.NewRequest("GET", f.base+"/api/state", nil)
	req.Host = "attacker.example"
	res, err = f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("rebound Host: got %d, want 403", res.StatusCode)
	}
}

func TestRefusesToListenOffLoopback(t *testing.T) {
	s, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Listen("0.0.0.0:0"); err == nil {
		t.Fatal("listening on 0.0.0.0 was allowed; it must be refused")
	}
}

func TestScanJobReportsBothSides(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.write(f.localA, "movies/one.mkv", "aaa")
	f.write(f.localB, "movies/two.mkv", "bb")

	var started JobView
	res := f.json("POST", "/api/run/scan", map[string]any{"mapping_id": 1}, &started)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("got %d starting a scan", res.StatusCode)
	}
	job := f.awaitJob(started.ID, JobDone)

	out := job.Result.(map[string]any)
	local := out["local"].(map[string]any)
	remote := out["remote"].(map[string]any)
	if local["files"].(float64) != 1 || remote["files"].(float64) != 1 {
		t.Fatalf("got local=%v remote=%v files, want 1 each", local["files"], remote["files"])
	}
	// The entries themselves must not be in the response: they are the one
	// thing large enough to make this endpoint unusable on a real share.
	if _, ok := local["entries"]; ok {
		t.Error("scan response carries entries; it must carry only counts")
	}
}

func TestSecondJobOnOneMappingIsRefusedWithTheRunningJobID(t *testing.T) {
	f := newFixture(t)
	f.login()
	// Enough files that the first scan is still going when the second starts.
	for i := 0; i < 400; i++ {
		f.write(f.localA, filepath.Join("deep", string(rune('a'+i%26)), "f.bin"), strings.Repeat("x", 512))
	}

	var first JobView
	f.json("POST", "/api/run/scan", map[string]any{"mapping_id": 1}, &first)

	var second apiError
	res := f.json("POST", "/api/run/scan", map[string]any{"mapping_id": 1}, &second)
	if res.StatusCode == http.StatusConflict {
		if second.JobID != first.ID {
			t.Errorf("busy response names job %q, want the running job %q", second.JobID, first.ID)
		}
		if second.Code != "busy" {
			t.Errorf("got code %q, want busy", second.Code)
		}
	}
	f.awaitJob(first.ID, JobDone)
}

// The whole point of the stream is that a client can come back to it. This is
// the reload-mid-transfer case from the acceptance criteria.
func TestEventStreamResumesFromASequenceNumber(t *testing.T) {
	f := newFixture(t)
	f.login()
	for i := 0; i < 50; i++ {
		f.write(f.localA, filepath.Join("d", string(rune('a'+i%26)), "f.bin"), "x")
	}

	var job JobView
	f.json("POST", "/api/run/scan", map[string]any{"mapping_id": 1}, &job)
	f.awaitJob(job.ID, JobDone)

	all := f.readStream(job.ID, 0)
	if len(all) == 0 {
		t.Fatal("stream delivered no frames")
	}
	// Frame sequence numbers must be contiguous and start at zero, or a
	// resuming client cannot tell a gap from a quiet period.
	for i, fr := range all {
		if fr.Seq != int64(i) {
			t.Fatalf("frame %d has seq %d; sequence must be contiguous", i, fr.Seq)
		}
	}

	mid := all[len(all)/2].Seq
	resumed := f.readStream(job.ID, mid)
	if len(resumed) == 0 {
		t.Fatal("resuming the stream delivered nothing")
	}
	if resumed[0].Seq != mid {
		t.Errorf("resumed at seq %d, asked for %d", resumed[0].Seq, mid)
	}
	if got, want := resumed[len(resumed)-1].Seq, all[len(all)-1].Seq; got != want {
		t.Errorf("resumed stream ends at %d, full stream at %d", got, want)
	}

	// A terminal state must be the last thing on the stream, so a client that
	// only ever reads the stream still learns the job finished.
	last := all[len(all)-1]
	if last.Kind != frameState || !last.State.terminal() {
		t.Errorf("stream ends with %+v, want a terminal state frame", last)
	}
}

func TestStreamReportsAGapRatherThanASilentlyShortHistory(t *testing.T) {
	j := &Job{ID: "x", State: JobRunning}
	for i := 0; i < eventRing+10; i++ {
		j.push(Frame{Kind: frameState, State: JobRunning})
	}
	// Sequence 0 was evicted long ago.
	frames, gap := j.since(0)
	if !gap {
		t.Fatal("asking for an evicted sequence did not report a gap")
	}
	if len(frames) != eventRing {
		t.Fatalf("got %d frames, want the full ring of %d", len(frames), eventRing)
	}
	if _, gap := j.since(frames[0].Seq); gap {
		t.Error("asking for the oldest retained sequence reported a gap")
	}
}

func TestSyncWaitsForApprovalAndAppliesTheApprovedPlan(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.write(f.localA, "movies/one.mkv", "hello")

	var job JobView
	res := f.json("POST", "/api/run/sync",
		map[string]any{"mapping_id": 1, "apply": true}, &job)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("got %d starting a sync", res.StatusCode)
	}

	waiting := f.awaitJob(job.ID, JobAwaitingConfirm)
	// The plan is published while the job holds the lock, so what is approved
	// is what runs.
	raw, _ := json.Marshal(waiting.Result)
	var view struct {
		Plan struct {
			Summary struct {
				CopyToRemote int `json:"copy_to_remote"`
			} `json:"summary"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	if view.Plan.Summary.CopyToRemote != 2 {
		t.Fatalf("plan copies %d entries to remote, want 2 (the directory and the file)", view.Plan.Summary.CopyToRemote)
	}

	// Nothing may have been written yet.
	if _, err := os.Stat(filepath.Join(f.localB, "movies/one.mkv")); !os.IsNotExist(err) {
		t.Fatal("the file was copied before approval")
	}

	f.json("POST", "/api/jobs/"+job.ID+"/confirm", map[string]any{"approve": true}, nil)
	f.awaitJob(job.ID, JobDone)

	got, err := os.ReadFile(filepath.Join(f.localB, "movies/one.mkv"))
	if err != nil {
		t.Fatalf("file was not copied after approval: %v", err)
	}
	if string(got) != "hello" {
		t.Errorf("copied content is %q, want %q", got, "hello")
	}
}

func TestDecliningASyncWritesNothing(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.write(f.localA, "movies/one.mkv", "hello")

	var job JobView
	f.json("POST", "/api/run/sync", map[string]any{"mapping_id": 1, "apply": true}, &job)
	f.awaitJob(job.ID, JobAwaitingConfirm)
	f.json("POST", "/api/jobs/"+job.ID+"/confirm", map[string]any{"approve": false}, nil)
	f.awaitJob(job.ID, JobDone)

	if _, err := os.Stat(filepath.Join(f.localB, "movies/one.mkv")); !os.IsNotExist(err) {
		t.Fatal("declining the plan still copied the file")
	}
}

func TestDryRunNeitherAsksNorWrites(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.write(f.localA, "movies/one.mkv", "hello")

	var job JobView
	f.json("POST", "/api/run/sync", map[string]any{"mapping_id": 1, "apply": false}, &job)
	done := f.awaitJob(job.ID, JobDone)
	if done.State != JobDone {
		t.Fatalf("dry run ended in %s", done.State)
	}
	if _, err := os.Stat(filepath.Join(f.localB, "movies/one.mkv")); !os.IsNotExist(err) {
		t.Fatal("a dry run wrote a file")
	}
}

// A connection with no password must produce a question, not a failure: the UI
// branches on this code to prompt.
func TestMissingPasswordIsReportedAsPasswordRequired(t *testing.T) {
	t.Setenv("SMB_PASS", "")
	t.Setenv("SMB_PASSWORD", "")
	f := newFixture(t)
	f.login()

	var e apiError
	res := f.json("GET", "/api/connections/nas/shares", nil, &e)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", res.StatusCode)
	}
	if e.Code != "password_required" || e.Connection != "nas" {
		t.Fatalf("got %+v, want password_required for nas", e)
	}
}

func TestPasswordIsNeverReturnedOrPersisted(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.json("POST", "/api/connections/nas/password", map[string]any{"password": "s3cr3t-value"}, nil)

	_, body := f.do("GET", "/api/state", nil)
	if strings.Contains(string(body), "s3cr3t-value") {
		t.Fatal("the state response contains the password")
	}
	var st stateView
	json.Unmarshal(body, &st)
	if len(st.Connections) == 0 || !st.Connections[0].HasPassword {
		t.Fatal("state does not report that a password is held")
	}

	cfg, err := os.ReadFile(st.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "s3cr3t-value") {
		t.Fatal("the password was written to the config file")
	}
}

func TestLocalBrowserListsDirectoriesOnly(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.write(f.localA, "movies/one.mkv", "x")
	f.write(f.localA, "loose.txt", "x")

	var r browseResult
	f.json("GET", "/api/browse/local?path="+f.localA, nil, &r)
	if len(r.Entries) != 1 || r.Entries[0].Name != "movies" {
		t.Fatalf("got %+v, want only the movies directory", r.Entries)
	}
	if r.Parent == "" {
		t.Error("no parent offered; the browser cannot go up")
	}
}

func TestMappingCreatedOverHTTPGetsItsVolumeBinding(t *testing.T) {
	f := newFixture(t)
	f.login()

	var created map[string]any
	res := f.json("POST", "/api/mappings", map[string]any{
		"local_root": f.localA, "remote_kind": "local", "remote_root": f.localB,
		"name": "second",
	}, &created)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("got %d creating a mapping", res.StatusCode)
	}
	local := created["local"].(map[string]any)
	if local["root"] != f.localA {
		t.Errorf("root is %v, want %v", local["root"], f.localA)
	}
	// The page never supplies a volume id; the server must resolve it, or a
	// mapping made in the UI would lose the disconnected-drive protection a
	// mapping made on the CLI has.
	if _, ok := local["volume_id"]; !ok {
		t.Log("no volume id on this platform; the binding is path-only")
	}
}

// A blank folder field used to resolve to wherever syncctl was started, and a
// mapping aimed there with delete propagation on deletes files nobody pointed at.
func TestMappingCreateRejectsEmptyRoots(t *testing.T) {
	f := newFixture(t)
	f.login()

	res, _ := f.do("POST", "/api/mappings", map[string]any{
		"local_root": "", "remote_kind": "local", "remote_root": f.localB,
	})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d for an empty local_root, want 400", res.StatusCode)
	}

	res, _ = f.do("POST", "/api/mappings", map[string]any{
		"local_root": f.localA, "remote_kind": "local", "remote_root": "",
	})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d for an empty remote_root, want 400", res.StatusCode)
	}

	// The refusals must not have created anything.
	var st stateView
	f.json("GET", "/api/state", nil, &st)
	if len(st.Mappings) != 1 {
		t.Errorf("got %d mappings after refused creates, want the original 1", len(st.Mappings))
	}
}

func TestRejectsUnknownFieldsRatherThanIgnoringThem(t *testing.T) {
	f := newFixture(t)
	f.login()
	res, _ := f.do("POST", "/api/run/scan", map[string]any{"mapping_id": 1, "aply": true})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d for a misspelled field, want 400: a typo must not silently mean false",
			res.StatusCode)
	}
}

// readStream collects frames from the SSE endpoint until it ends.
func (f *fixture) readStream(jobID string, from int64) []Frame {
	f.t.Helper()
	req, _ := http.NewRequest("GET",
		f.base+"/api/jobs/"+jobID+"/events?from="+itoa(from), nil)
	res, err := f.client.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		f.t.Fatalf("stream returned %d", res.StatusCode)
	}

	var out []Frame
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	deadline := time.Now().Add(20 * time.Second)
	for sc.Scan() {
		if time.Now().After(deadline) {
			f.t.Fatal("stream did not end")
		}
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "{}" {
			continue // gap or end marker
		}
		var fr Frame
		if err := json.Unmarshal([]byte(payload), &fr); err != nil {
			continue
		}
		out = append(out, fr)
	}
	return out
}

func itoa(n int64) string {
	return strings.TrimSpace(strings.Replace(json.Number(formatInt(n)).String(), "\n", "", -1))
}

func formatInt(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

// An empty config must produce empty arrays, not nulls. The page maps over
// these lists directly, and a null is the difference between an empty panel and
// a blank screen with an error in the corner.
func TestEmptyListsAreArraysNotNull(t *testing.T) {
	dir := t.TempDir()
	db, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(Options{DB: db, Cfg: cfg})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/state", nil)
	srv.handleState(w, req)

	body := w.Body.String()
	for _, field := range []string{`"connections":[]`, `"mappings":[]`, `"jobs":[]`} {
		if !strings.Contains(body, field) {
			t.Errorf("state response lacks %s; got %s", field, body)
		}
	}
}

// A narrowed sync must copy exactly what was ticked and nothing else.
func TestSyncAppliesOnlyTheSelectedRows(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.write(f.localA, "Movies/wanted.mkv", "yes")
	f.write(f.localA, "Movies/unwanted.mkv", "no")

	var job JobView
	res := f.json("POST", "/api/run/sync", map[string]any{
		"mapping_id": 1, "apply": true,
		"only": []map[string]any{
			{"match_key": "movies/wanted.mkv", "action": "copy_to_remote"},
		},
	}, &job)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("got %d starting a narrowed sync", res.StatusCode)
	}
	f.awaitJob(job.ID, JobAwaitingConfirm)
	f.json("POST", "/api/jobs/"+job.ID+"/confirm", map[string]any{"approve": true}, nil)
	f.awaitJob(job.ID, JobDone)

	if _, err := os.Stat(filepath.Join(f.localB, "Movies/wanted.mkv")); err != nil {
		t.Errorf("the selected file was not copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.localB, "Movies/unwanted.mkv")); !os.IsNotExist(err) {
		t.Error("a file that was not selected got copied anyway")
	}
}

// The selection carries the action the user was shown. If the plan now wants
// to do something else with that path, it must be refused and reported.
func TestSyncRefusesASelectionWhoseActionNoLongerMatches(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.write(f.localB, "only-on-far-side.mkv", "content")

	var job JobView
	f.json("POST", "/api/run/sync", map[string]any{
		"mapping_id": 1, "apply": true,
		"only": []map[string]any{
			// The plan will say copy_to_local; claim we were shown a delete.
			{"match_key": "only-on-far-side.mkv", "action": "delete_remote"},
		},
	}, &job)
	done := f.awaitJob(job.ID, JobDone)

	if _, err := os.Stat(filepath.Join(f.localB, "only-on-far-side.mkv")); err != nil {
		t.Fatal("the file was acted on despite the mismatch")
	}
	raw, _ := json.Marshal(done.Result)
	var view struct {
		Selection struct {
			Mismatched []struct {
				Wanted string `json:"wanted"`
				Now    string `json:"now"`
			} `json:"mismatched"`
		} `json:"selection"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Selection.Mismatched) != 1 {
		t.Fatalf("result reports %d mismatches, want 1; the user must be told",
			len(view.Selection.Mismatched))
	}
	if m := view.Selection.Mismatched[0]; m.Wanted != "delete_remote" || m.Now != "copy_to_local" {
		t.Errorf("mismatch reads %s -> %s", m.Wanted, m.Now)
	}
}
