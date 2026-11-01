package integration

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sean5446/smb-sync/internal/core"
	"github.com/sean5446/smb-sync/internal/events"
	"github.com/sean5446/smb-sync/internal/match"
	"github.com/sean5446/smb-sync/internal/scan"
)

// TestBenchmarkAllShares measures a cold scan of every disk share.
//
// The question it answers is whether a persistent cache is worth building. If a
// full scan is fast enough that a user would never prefer stale data, the cache
// is complexity with no payoff.
func TestBenchmarkAllShares(t *testing.T) {
	requireBench(t)
	ctx := context.Background()
	client, _ := connect(t, ctx)

	shares, err := client.ListShares(ctx)
	if err != nil {
		t.Fatalf("listing shares: %v", err)
	}

	type row struct {
		name        string
		files, dirs int64
		bytes       int64
		dur         time.Duration
		skipped     int
		err         string
	}
	var rows []row

	for _, si := range shares {
		if !si.Disk || si.Special {
			continue
		}
		r := row{name: si.Name}

		sh, err := client.Mount(ctx, si.Name, "")
		if err != nil {
			r.err = err.Error()
			rows = append(rows, r)
			continue
		}

		start := time.Now()
		res, err := scan.Walk(ctx, sh, match.New(core.CaseFold),
			scan.Options{Timeouts: core.DefaultTimeouts(), Workers: 4},
			events.Discard, core.SideRemote)
		r.dur = time.Since(start)
		sh.Close()

		if err != nil {
			r.err = err.Error()
		}
		if res != nil {
			r.files, r.dirs, r.bytes = res.Files, res.Dirs, res.Bytes
			r.skipped = len(res.Skipped)
		}
		rows = append(rows, r)
	}

	sort.Slice(rows, func(i, j int) bool { return rows[i].dur > rows[j].dur })

	fmt.Printf("\n%-12s %9s %8s %10s %9s %12s %10s\n",
		"SHARE", "FILES", "DIRS", "SIZE", "TIME", "DIRS/SEC", "FILES/SEC")
	var totF, totD, totB int64
	var totT time.Duration
	for _, r := range rows {
		if r.err != "" {
			fmt.Printf("%-12s  ERROR: %s\n", r.name, r.err)
			continue
		}
		secs := r.dur.Seconds()
		fmt.Printf("%-12s %9d %8d %10s %9s %12.0f %10.0f\n",
			r.name, r.files, r.dirs, humanBytes(r.bytes),
			r.dur.Round(10*time.Millisecond), float64(r.dirs)/secs, float64(r.files)/secs)
		totF += r.files
		totD += r.dirs
		totB += r.bytes
		totT += r.dur
	}
	fmt.Printf("%-12s %9d %8d %10s %9s\n", "TOTAL", totF, totD, humanBytes(totB),
		totT.Round(10*time.Millisecond))
	fmt.Println()
}

// TestBenchmarkWorkerScaling finds where added concurrency stops helping.
//
// Scan time over SMB is dominated by round trips, one per directory, so the
// useful question is how many directory listings the server will service in
// parallel before it stops rewarding more.
func TestBenchmarkWorkerScaling(t *testing.T) {
	requireBench(t)
	ctx := context.Background()
	client, _ := connect(t, ctx)

	target := benchShare(t)
	fmt.Printf("\nworker scaling on %q\n", target)
	fmt.Printf("%8s %10s %10s\n", "WORKERS", "TIME", "SPEEDUP")

	var base time.Duration
	for _, workers := range benchWorkerCounts() {
		sh, err := client.Mount(ctx, target, "")
		if err != nil {
			t.Fatalf("mount %s: %v", target, err)
		}

		start := time.Now()
		_, err = scan.Walk(ctx, sh, match.New(core.CaseFold),
			scan.Options{Timeouts: core.DefaultTimeouts(), Workers: workers},
			events.Discard, core.SideRemote)
		dur := time.Since(start)
		sh.Close()
		if err != nil {
			t.Fatalf("scan with %d workers: %v", workers, err)
		}

		if base == 0 {
			base = dur
		}
		fmt.Printf("%8d %10s %9.2fx\n", workers, dur.Round(10*time.Millisecond),
			base.Seconds()/dur.Seconds())
	}
	fmt.Println()
}

// requireBench gates the benchmarks.
//
// They scan whole shares repeatedly and take about ten minutes against the
// reference server, so they must not run as part of `go test ./...`. A test
// suite people avoid running is worse than no suite.
//
// Run them deliberately: BENCH=1 go test ./test/integration/ -run Benchmark -v
func requireBench(t *testing.T) {
	t.Helper()
	if os.Getenv("BENCH") == "" {
		t.Skip("set BENCH=1 to run benchmarks (they scan entire shares)")
	}
}

// benchWorkerCounts is the concurrency ladder, overridable so the knee can be
// probed without editing the test.
func benchWorkerCounts() []int {
	if v := os.Getenv("BENCH_WORKERS"); v != "" {
		var out []int
		for _, f := range strings.Split(v, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(f)); err == nil && n > 0 {
				out = append(out, n)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []int{1, 2, 4, 8, 16}
}

// benchShare picks the share with the most directories, since directories are
// what cost time.
func benchShare(t *testing.T) string {
	if s := os.Getenv("BENCH_SHARE"); s != "" {
		return s
	}
	return "Documents"
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit && exp < 5; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
