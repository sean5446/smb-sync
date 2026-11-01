package state

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// Two processes applying plans to one mapping would interleave staging and
// promotion sequences on the same files, so the second must be refused.
func TestLockExcludesASecondHolder(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	lock, err := db.AcquireLock(ctx, 1, "job1")
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}

	if _, err := db.AcquireLock(ctx, 1, "job2"); err == nil {
		t.Fatal("a second holder must be refused while the first is alive")
	} else if !contains(err.Error(), "another process") {
		t.Errorf("the error should explain who holds it, got %q", err)
	}

	// A different mapping is unaffected.
	other, err := db.AcquireLock(ctx, 2, "job3")
	if err != nil {
		t.Fatalf("a different mapping should be lockable: %v", err)
	}
	other.Release()

	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	again, err := db.AcquireLock(ctx, 1, "job4")
	if err != nil {
		t.Fatalf("after release the lock should be available: %v", err)
	}
	again.Release()
}

// A crashed holder must not wedge the mapping forever: the lock is taken over
// once its heartbeat goes stale.
func TestStaleLockIsTakenOver(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	// A holder that died: present in the table, heartbeat well past the TTL.
	dead := time.Now().Add(-2 * LockTTL).UnixNano()
	if _, err := db.db.Exec(`
INSERT INTO job_locks (mapping_id, job_id, pid, host, acquired_at, heartbeat_at)
VALUES (?,?,?,?,?,?)`, 1, "crashed", 99999, "ghost", dead, dead); err != nil {
		t.Fatal(err)
	}

	lock, err := db.AcquireLock(ctx, 1, "fresh")
	if err != nil {
		t.Fatalf("a stale lock should be taken over: %v", err)
	}
	defer lock.Release()

	job, _, _, held := db.LockHolder(ctx, 1)
	if !held || job != "fresh" {
		t.Errorf("holder = %q held=%v, want the new job", job, held)
	}
}

// Release is scoped to the job id, so a process that lost its lock to a
// takeover cannot release the new holder's.
func TestReleaseDoesNotStealAnotherHoldersLock(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	stale := &Lock{db: db, mappingID: 1, jobID: "old",
		stop: make(chan struct{}), done: make(chan struct{})}
	close(stale.done)

	live, err := db.AcquireLock(ctx, 1, "new")
	if err != nil {
		t.Fatal(err)
	}
	defer live.Release()

	if err := stale.Release(); err != nil {
		t.Fatal(err)
	}
	if job, _, _, held := db.LockHolder(ctx, 1); !held || job != "new" {
		t.Errorf("the live lock was released by the stale holder: job=%q held=%v", job, held)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
