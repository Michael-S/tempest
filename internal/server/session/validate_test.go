package session

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeClock is a manually advanced clock for validator tests.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// TestValidatorCachesLiveSession checks that a positive answer is served from
// the cache for the TTL, so asset requests do not all hit the database.
func TestValidatorCachesLiveSession(t *testing.T) {
	calls := 0
	v := NewValidator(30*time.Second, func(id string) (string, bool, error) {
		calls++
		return "acct-" + id, true, nil
	})
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	v.SetClock(clock.Now)

	for i := 0; i < 10; i++ {
		accountID, ok, err := v.Valid("s1")
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "acct-s1", accountID)
	}
	assert.Equal(t, 1, calls, "a live session must be cached for the TTL")

	// Once the TTL passes, the next call asks again.
	clock.Advance(31 * time.Second)
	_, ok, err := v.Valid("s1")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, 2, calls)
}

// TestRevokedSessionRejectedImmediately is the core revocation property: a
// revoke drops a cached positive at once, without waiting for the TTL, and the
// answer stays revoked (the entry never expires).
func TestRevokedSessionRejectedImmediately(t *testing.T) {
	calls := 0
	v := NewValidator(time.Hour, func(id string) (string, bool, error) {
		calls++
		return "acct", true, nil
	})
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	v.SetClock(clock.Now)

	_, ok, err := v.Valid("s1")
	require.NoError(t, err)
	require.True(t, ok)

	v.MarkRevoked("s1")

	for i := 0; i < 3; i++ {
		_, ok, err := v.Valid("s1")
		require.NoError(t, err)
		assert.False(t, ok, "a revoked session must be rejected")
	}
	assert.Equal(t, 1, calls, "the revoked answer must not fall back to the database")

	// The revoke is permanent for the life of the process.
	clock.Advance(365 * 24 * time.Hour)
	_, ok, err = v.Valid("s1")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, 1, calls)
}

// TestValidatorCachesUnknownSession checks that junk cookies are answered
// negatively without a database hit on every request.
func TestValidatorCachesUnknownSession(t *testing.T) {
	calls := 0
	v := NewValidator(time.Minute, func(id string) (string, bool, error) {
		calls++
		return "", false, nil
	})
	for i := 0; i < 5; i++ {
		_, ok, err := v.Valid("junk")
		require.NoError(t, err)
		assert.False(t, ok)
	}
	assert.Equal(t, 1, calls)
}

// TestValidatorLookupErrorsAreNotCached checks that a database failure does not
// poison the cache: the next call retries.
func TestValidatorLookupErrorsAreNotCached(t *testing.T) {
	boom := errors.New("database is down")
	calls := 0
	v := NewValidator(time.Minute, func(id string) (string, bool, error) {
		calls++
		if calls == 1 {
			return "", false, boom
		}
		return "acct", true, nil
	})

	_, _, err := v.Valid("s1")
	require.ErrorIs(t, err, boom)

	accountID, ok, err := v.Valid("s1")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "acct", accountID)
	assert.Equal(t, 2, calls)
}

// TestValidatorForgotEntryAsksAgain checks that Forget (used when the purge
// deletes a row) clears the cached answer.
func TestValidatorForgotEntryAsksAgain(t *testing.T) {
	calls := 0
	v := NewValidator(time.Hour, func(id string) (string, bool, error) {
		calls++
		return "acct", true, nil
	})
	_, ok, err := v.Valid("s1")
	require.NoError(t, err)
	require.True(t, ok)

	v.Forget("s1")
	_, ok, err = v.Valid("s1")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, 2, calls)
}

// TestEmptySessionIDIsNeverValid: a cookie minted before session ids existed
// has no id and must not be accepted, even if the lookup would say yes.
func TestEmptySessionIDIsNeverValid(t *testing.T) {
	v := NewValidator(time.Minute, func(id string) (string, bool, error) {
		t.Fatalf("lookup called with empty id")
		return "", false, nil
	})
	_, ok, err := v.Valid("")
	require.NoError(t, err)
	assert.False(t, ok)
}

// TestValidatorBoundsJunkCache: a stream of unknown ids must not grow the
// cache without bound, but a real session still gets cached.
func TestValidatorBoundsJunkCache(t *testing.T) {
	calls := 0
	v := NewValidator(time.Hour, func(id string) (string, bool, error) {
		calls++
		if id == "real" {
			return "acct", true, nil
		}
		return "", false, nil
	})
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	v.SetClock(clock.Now)

	for i := 0; i < maxCacheEntries+50; i++ {
		_, ok, err := v.Valid(fmt.Sprintf("junk-%d", i))
		require.NoError(t, err)
		assert.False(t, ok)
	}

	v.mu.Lock()
	size := len(v.cache)
	v.mu.Unlock()
	assert.LessOrEqual(t, size, maxCacheEntries)

	// With the cache full, a new junk id is re-checked against the database
	// on every request instead of being remembered...
	before := calls
	for i := 0; i < 3; i++ {
		_, ok, err := v.Valid("junk-not-cached")
		require.NoError(t, err)
		assert.False(t, ok)
	}
	assert.Equal(t, before+3, calls)

	// ...but a live session is still cached.
	_, ok, err := v.Valid("real")
	require.NoError(t, err)
	assert.True(t, ok)
	before = calls
	_, ok, err = v.Valid("real")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, before, calls)
}

// TestIDKeyRoundTrips checks the cookie-to-table id mapping.
func TestIDKeyRoundTrips(t *testing.T) {
	id := GenSessionID()
	key := IDKey(id)
	assert.Len(t, key, 43, "32 bytes of base64url without padding")
	assert.NotContains(t, key, "=")
	assert.Equal(t, key, IDKey(append([]byte(nil), id...)),
		"the key must be a pure function of the bytes")
}
