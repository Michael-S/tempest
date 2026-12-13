package servermain

import (
	"sync"
	"time"
)

// rateLimiter is a small in-memory sliding-window limiter, keyed by an
// arbitrary string (a remote IP for M2-05's guest identities). It is
// deliberately simple:
//
//   - state is per process and resets on restart: a limiter is a speed bump,
//     not an accounting system;
//   - only the timestamps inside the current window are kept, so a quiet key
//     costs nothing;
//   - the map is bounded. When it is full, expired entries are dropped; if it
//     is still full, the call is allowed without being recorded. That favours
//     availability over the limit when an attacker drives many keys, which is
//     acceptable because the limit protects account creation, not a
//     privilege boundary.
//
// M4-07 (email from apps) reuses this type for its send limit.
type rateLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	now    func() time.Time
	hits   map[string][]time.Time
}

// maxRateLimiterKeys bounds the number of tracked keys. Real deployments see
// far fewer distinct visitors per window; the bound only matters under abuse.
const maxRateLimiterKeys = 10000

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		limit:  limit,
		window: window,
		now:    time.Now,
		hits:   make(map[string][]time.Time),
	}
}

// Allow records an attempt for key and reports whether it is within the
// limit. The check and the record are one operation, so concurrent callers
// cannot both slip past the last slot.
func (l *rateLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	cutoff := now.Add(-l.window)

	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}

	if len(kept) >= l.limit {
		l.hits[key] = kept
		return false
	}

	if _, tracked := l.hits[key]; !tracked && len(l.hits) >= maxRateLimiterKeys {
		l.pruneAll(cutoff)
		if len(l.hits) >= maxRateLimiterKeys {
			// Fail open: do not let a flood of distinct keys turn this
			// into an outage, and do not grow the map.
			return true
		}
	}
	l.hits[key] = append(kept, now)
	return true
}

// pruneAll drops keys with no timestamps left in the window. The caller holds
// l.mu.
func (l *rateLimiter) pruneAll(cutoff time.Time) {
	for key, hits := range l.hits {
		kept := hits[:0]
		for _, t := range hits {
			if t.After(cutoff) {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(l.hits, key)
		} else {
			l.hits[key] = kept
		}
	}
}

// SetClock replaces the clock. Tests use it to advance the window without
// sleeping.
func (l *rateLimiter) SetClock(now func() time.Time) {
	l.mu.Lock()
	l.now = now
	l.mu.Unlock()
}
