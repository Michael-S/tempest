package servermain

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestRateLimiterEvictsOldestKeyWhenFull covers the capacity path: a full map
// evicts the least-recently-active key, records the new key, and the new key
// is still limited on its next request.
func TestRateLimiterEvictsOldestKeyWhenFull(t *testing.T) {
	lim := newRateLimiter(1, time.Hour)
	lim.maxKeys = 2
	now := time.Now()
	lim.SetClock(func() time.Time { return now })

	assert.True(t, lim.Allow("a"))
	now = now.Add(10 * time.Minute)
	assert.True(t, lim.Allow("b"))
	now = now.Add(10 * time.Minute)
	assert.True(t, lim.Allow("c"))

	assert.Len(t, lim.hits, 2)
	assert.NotContains(t, lim.hits, "a", "the oldest key must be evicted")
	assert.Contains(t, lim.hits, "c")
	assert.False(t, lim.Allow("c"), "the new key is still limited")
}

// TestRateLimiterFullMapDoesNotBypassLimit is the audit finding: a full map
// must not let a new key through unrecorded and unlimited.
func TestRateLimiterFullMapDoesNotBypassLimit(t *testing.T) {
	lim := newRateLimiter(1, time.Hour)
	lim.maxKeys = 1
	now := time.Now()
	lim.SetClock(func() time.Time { return now })

	assert.True(t, lim.Allow("a"))
	assert.False(t, lim.Allow("a"), "limit check comes before capacity handling")

	now = now.Add(time.Minute)
	assert.True(t, lim.Allow("b"))
	assert.NotContains(t, lim.hits, "a", "the old key is evicted")
	assert.Len(t, lim.hits, 1)
	assert.False(t, lim.Allow("b"), "the new key was recorded, not bypassed")
}

// TestRateLimiterPrunesExpiredBeforeEviction asserts expired keys free
// capacity before any live key is evicted.
func TestRateLimiterPrunesExpiredBeforeEviction(t *testing.T) {
	lim := newRateLimiter(1, time.Hour)
	lim.maxKeys = 2
	now := time.Now()
	lim.SetClock(func() time.Time { return now })

	assert.True(t, lim.Allow("a"))
	now = now.Add(30 * time.Minute)
	assert.True(t, lim.Allow("b"))
	now = now.Add(31 * time.Minute)

	assert.True(t, lim.Allow("new"))
	assert.NotContains(t, lim.hits, "a", "the expired key is pruned")
	assert.Contains(t, lim.hits, "b", "a live key is not evicted")
	assert.Contains(t, lim.hits, "new")
	assert.Len(t, lim.hits, 2)
}

// TestRateLimiterExistingKeyAtLimitStillDenied asserts capacity logic does not
// change the denial of an already-tracked over-limit key.
func TestRateLimiterExistingKeyAtLimitStillDenied(t *testing.T) {
	lim := newRateLimiter(2, time.Hour)
	now := time.Now()
	lim.SetClock(func() time.Time { return now })

	assert.True(t, lim.Allow("a"))
	assert.True(t, lim.Allow("a"))
	assert.False(t, lim.Allow("a"))
	assert.Len(t, lim.hits, 1)
}
