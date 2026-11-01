package state

import (
	"context"
	"fmt"
	"os"
	"time"
)

// LockTTL is how long a lock survives without a heartbeat.
//
// Long enough that a busy process never loses its lock mid-transfer, short
// enough that a crash does not wedge a mapping for an annoying length of time.
const LockTTL = 60 * time.Second

// heartbeatInterval must be comfortably shorter than LockTTL so a brief stall
// cannot expire a live lock.
const heartbeatInterval = 15 * time.Second

// Lock is a held job lock. Release it when the job ends.
type Lock struct {
	db        *DB
	mappingID int
	jobID     string
	stop      chan struct{}
	done      chan struct{}
}

// AcquireLock takes the write lock for a mapping.
//
// It fails rather than waiting: two processes syncing one mapping is a
// situation the user should know about, not one to paper over by queueing.
func (d *DB) AcquireLock(ctx context.Context, mappingID int, jobID string) (*Lock, error) {
	host, _ := os.Hostname()
	now := time.Now()
	stale := now.Add(-LockTTL).UnixNano()

	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var (
		holderJob  string
		holderPID  int
		holderHost string
		heartbeat  int64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT job_id, pid, host, heartbeat_at FROM job_locks WHERE mapping_id = ?`,
		mappingID).Scan(&holderJob, &holderPID, &holderHost, &heartbeat)

	switch {
	case err == nil && heartbeat >= stale:
		return nil, fmt.Errorf(
			"mapping %d is being synced by another process (job %s, pid %d on %s); "+
				"wait for it to finish or stop it",
			mappingID, holderJob, holderPID, holderHost)
	case err == nil:
		// Stale: the holder died without releasing. Take it over.
		if _, err := tx.ExecContext(ctx, `DELETE FROM job_locks WHERE mapping_id = ?`, mappingID); err != nil {
			return nil, err
		}
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO job_locks (mapping_id, job_id, pid, host, acquired_at, heartbeat_at)
VALUES (?,?,?,?,?,?)`,
		mappingID, jobID, os.Getpid(), host, now.UnixNano(), now.UnixNano()); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	l := &Lock{db: d, mappingID: mappingID, jobID: jobID,
		stop: make(chan struct{}), done: make(chan struct{})}
	go l.heartbeat()
	return l, nil
}

func (l *Lock) heartbeat() {
	defer close(l.done)
	t := time.NewTicker(heartbeatInterval)
	defer t.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-t.C:
			_, _ = l.db.db.Exec(
				`UPDATE job_locks SET heartbeat_at = ? WHERE mapping_id = ? AND job_id = ?`,
				time.Now().UnixNano(), l.mappingID, l.jobID)
		}
	}
}

// Release drops the lock. It is safe to call more than once.
func (l *Lock) Release() error {
	select {
	case <-l.stop:
		return nil
	default:
		close(l.stop)
	}
	<-l.done
	// Scoped to this job id so a lock taken over after a stale expiry is never
	// released by the process that lost it.
	_, err := l.db.db.Exec(
		`DELETE FROM job_locks WHERE mapping_id = ? AND job_id = ?`, l.mappingID, l.jobID)
	return err
}

// LockHolder reports who holds a mapping's lock, for doctor and error messages.
func (d *DB) LockHolder(ctx context.Context, mappingID int) (jobID string, pid int, host string, held bool) {
	var heartbeat int64
	err := d.db.QueryRowContext(ctx,
		`SELECT job_id, pid, host, heartbeat_at FROM job_locks WHERE mapping_id = ?`,
		mappingID).Scan(&jobID, &pid, &host, &heartbeat)
	if err != nil {
		return "", 0, "", false
	}
	return jobID, pid, host, heartbeat >= time.Now().Add(-LockTTL).UnixNano()
}
