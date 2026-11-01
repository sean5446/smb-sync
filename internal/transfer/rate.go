package transfer

import (
	"sync"
	"time"
)

// rate tracks throughput over a short rolling window plus a running average.
//
// Two numbers rather than one because they answer different questions: the
// windowed rate shows what the link is doing now, the average predicts when a
// long transfer will finish. A single number does neither well.
type rate struct {
	mu      sync.Mutex
	started time.Time
	total   int64

	window  time.Duration
	samples []sample
	maxAge  time.Duration
}

type sample struct {
	at    time.Time
	bytes int64
}

func newRate() *rate {
	return &rate{started: time.Now(), window: 3 * time.Second, maxAge: 5 * time.Second}
}

func (r *rate) add(n int64) {
	if n <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.total += n
	r.samples = append(r.samples, sample{at: now, bytes: n})

	cutoff := now.Add(-r.maxAge)
	i := 0
	for ; i < len(r.samples) && r.samples[i].at.Before(cutoff); i++ {
	}
	if i > 0 {
		r.samples = append(r.samples[:0], r.samples[i:]...)
	}
}

// current returns bytes per second over the recent window, or 0 when there is
// not enough data to be meaningful. Reporting a wild number from two samples is
// worse than reporting nothing: the UI shows an em dash instead.
func (r *rate) current() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.samples) < 2 {
		return 0
	}
	cutoff := time.Now().Add(-r.window)
	var sum int64
	first := r.samples[len(r.samples)-1].at
	for _, s := range r.samples {
		if s.at.Before(cutoff) {
			continue
		}
		if s.at.Before(first) {
			first = s.at
		}
		sum += s.bytes
	}
	elapsed := time.Since(first).Seconds()
	if elapsed <= 0 {
		return 0
	}
	return float64(sum) / elapsed
}

func (r *rate) average() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	elapsed := time.Since(r.started).Seconds()
	if elapsed <= 0 {
		return 0
	}
	return float64(r.total) / elapsed
}

func (r *rate) done() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.total
}

// eta estimates seconds remaining from the average rate, which is steadier
// than the window for a long transfer.
func (r *rate) eta(remaining int64) float64 {
	avg := r.average()
	if avg <= 0 || remaining <= 0 {
		return 0
	}
	return float64(remaining) / avg
}
