// Package integration exercises the real SMB server from .env.
//
// These tests are skipped unless a .env file with smb_share/smb_user/smb_pass
// is present at the repository root. .env is test-only configuration: the
// application never reads it at runtime, and it is gitignored.
//
// Run with: go test ./test/integration/ -v
package integration

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/match"
	"github.com/sean5446/smb-sync/internal/scan"
	"github.com/sean5446/smb-sync/internal/smb"
)

type creds struct{ host, user, pass string }

// loadEnv reads the repo-root .env. It is deliberately minimal: this is test
// configuration, not a runtime code path.
func loadEnv(t *testing.T) creds {
	t.Helper()
	path := filepath.Join("..", "..", ".env")
	f, err := os.Open(path)
	if err != nil {
		t.Skip("no .env at repository root; skipping live SMB tests")
	}
	defer f.Close()

	c := creds{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "smb_share", "smb_ip", "smb_host":
			c.host = strings.TrimSpace(v)
		case "smb_user":
			c.user = strings.TrimSpace(v)
		case "smb_pass":
			c.pass = strings.TrimSpace(v)
		}
	}
	if c.host == "" {
		t.Skip(".env has no smb_share; skipping live SMB tests")
	}
	return c
}

func connect(t *testing.T, ctx context.Context) (*smb.Client, creds) {
	t.Helper()
	c := loadEnv(t)
	conn := core.Connection{Name: "test", Host: c.host, Port: 445, Username: c.user}
	client, err := smb.Connect(ctx, conn, c.pass, core.DefaultTimeouts())
	if err != nil {
		t.Skipf("cannot reach %s: %v", c.host, err)
	}
	t.Cleanup(func() { client.Close() })
	return client, c
}

func TestConnectAndEnumerateShares(t *testing.T) {
	ctx := context.Background()
	client, _ := connect(t, ctx)

	shares, err := client.ListShares(ctx)
	if err != nil {
		t.Fatalf("listing shares: %v", err)
	}
	if len(shares) == 0 {
		t.Fatal("no shares returned")
	}

	byName := map[string]smb.ShareInfo{}
	for _, s := range shares {
		byName[s.Name] = s
	}

	// IPC$ must be identified from the server's own type flag, not guessed from
	// its name.
	if ipc, ok := byName["IPC$"]; ok && !ipc.Special {
		t.Error("IPC$ should be flagged special by its share type")
	}
	// A share whose name merely looks unusual must not be filtered. "!programs"
	// is a real disk share on this server.
	if p, ok := byName["!programs"]; ok {
		if p.Special {
			t.Error(`"!programs" is a real disk share and must not be flagged special`)
		}
		if !p.Disk {
			t.Error(`"!programs" should be a disk share`)
		}
	}
}

func TestScanVideoShareWithoutMounting(t *testing.T) {
	ctx := context.Background()
	client, _ := connect(t, ctx)

	share, err := client.Mount(ctx, "Video", "")
	if err != nil {
		t.Skipf("cannot mount Video: %v", err)
	}
	defer share.Close()

	start := time.Now()
	res, err := scan.Walk(ctx, share, match.New(core.CaseFold),
		scan.Options{Timeouts: core.DefaultTimeouts()}, events.Discard, core.SideRemote)
	if err != nil {
		t.Fatalf("scanning Video: %v", err)
	}
	if res.Files == 0 {
		t.Fatal("Video scan returned no files")
	}
	t.Logf("scanned %d files, %d dirs, %d bytes in %s",
		res.Files, res.Dirs, res.Bytes, time.Since(start).Round(time.Millisecond))

	// Metadata must come from the directory listing. If these are empty, the
	// scanner has silently regressed to needing a stat per file.
	var withID, withCreate int
	for _, e := range res.Entries {
		if e.FileID != 0 {
			withID++
		}
		if e.CreateTimeNS != 0 {
			withCreate++
		}
	}
	if withID == 0 {
		t.Error("no entry carried a server file id; rename detection depends on it")
	}
	if withCreate == 0 {
		t.Error("no entry carried a creation time; it is in the listing already")
	}
}

// The requirement this whole project exists for: a scan of a real network share
// must be interruptible. Meld and Unison are not, because they go through a
// mount.
func TestScanIsCancellableMidFlight(t *testing.T) {
	ctx := context.Background()
	client, _ := connect(t, ctx)

	share, err := client.Mount(ctx, "Video", "")
	if err != nil {
		t.Skipf("cannot mount Video: %v", err)
	}
	defer share.Close()

	scanCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := scan.Walk(scanCtx, share, match.New(core.CaseFold),
			scan.Options{Timeouts: core.DefaultTimeouts()}, events.Discard, core.SideRemote)
		done <- err
	}()

	time.Sleep(150 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a cancelled scan should report an error, not success")
		}
		if !errors.Is(err, context.Canceled) {
			t.Logf("cancelled with: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("scan did not stop within 10s of cancellation")
	}
}

// Phase 3 refuses to write without a free-space check, so prove the call works
// against the real server before anything depends on it. This is also the bug
// the cloudsoda fork originally existed to fix.
func TestRemoteFreeSpaceIsReported(t *testing.T) {
	ctx := context.Background()
	client, _ := connect(t, ctx)

	share, err := client.Mount(ctx, "Video", "")
	if err != nil {
		t.Skipf("cannot mount Video: %v", err)
	}
	defer share.Close()

	total, free, err := share.Statfs(ctx)
	if err != nil {
		t.Fatalf("Statfs: %v", err)
	}
	if total == 0 {
		t.Error("total size reported as zero")
	}
	if free > total {
		t.Errorf("free (%d) exceeds total (%d)", free, total)
	}
	t.Logf("%d bytes free of %d", free, total)
}

// An unreachable host must fail fast on the connect deadline rather than
// blocking. 203.0.113.0/24 is the reserved TEST-NET-3 range and blackholes.
func TestUnreachableHostFailsFast(t *testing.T) {
	to := core.DefaultTimeouts()
	to.Connect = 2 * time.Second

	start := time.Now()
	_, err := smb.Connect(context.Background(),
		core.Connection{Name: "dead", Host: "203.0.113.1", Port: 445}, "", to)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected a connection error")
	}
	if elapsed > 5*time.Second {
		t.Errorf("took %s to fail; the connect deadline is not being enforced", elapsed)
	}
}
