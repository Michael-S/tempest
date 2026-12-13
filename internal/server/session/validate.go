package session

import (
	"sync"
	"time"
)

// Validator answers "may this session still act?" against the server-side
// sessions table, with a small in-memory cache.
//
// Two properties matter:
//
//   - Static assets and the shell's polling traffic must not hit the database
//     on every request. A positive answer is cached for ttl.
//   - A revocation must take effect at once, everywhere in the process. Revokes
//     mark the id in this cache before they are written, and a marked entry
//     never expires, so no stale positive can survive one.
//
// The lookup is supplied by the caller (the server), which owns the database.
type Validator struct {
	mu     sync.Mutex
	ttl    time.Duration
	now    func() time.Time
	lookup Lookup
	cache  map[string]cacheEntry
}

// maxCacheEntries bounds the cache. Real deployments have a handful of live
// sessions per account; the bound only matters when a client presents a stream
// of made-up session ids and the server would otherwise remember every one.
const maxCacheEntries = 10000

// Lookup reports whether a session id names a live session, and the account it
// belongs to. ok is false for an unknown or revoked id.
type Lookup func(id string) (accountID string, ok bool, err error)

type cacheEntry struct {
	accountID string
	valid     bool
	// revoked entries never expire: once a session is gone it stays gone.
	revoked bool
	expires time.Time
}

// NewValidator returns a Validator that caches answers for ttl. A non-positive
// ttl disables positive caching (every call asks lookup) and is what tests use
// when they want to observe the database directly.
func NewValidator(ttl time.Duration, lookup Lookup) *Validator {
	return &Validator{
		ttl:    ttl,
		now:    time.Now,
		lookup: lookup,
		cache:  make(map[string]cacheEntry),
	}
}

// Valid reports whether id names a live session and, if so, the account id.
func (v *Validator) Valid(id string) (accountID string, ok bool, err error) {
	if id == "" {
		return "", false, nil
	}

	v.mu.Lock()
	now := v.now()
	if e, found := v.cache[id]; found && (e.revoked || e.expires.After(now)) {
		v.mu.Unlock()
		return e.accountID, e.valid, nil
	}
	v.mu.Unlock()

	accountID, ok, err = v.lookup(id)
	if err != nil {
		return "", false, err
	}

	v.mu.Lock()
	// Do not resurrect a revoke that landed while the lookup was in flight,
	// and do not let a stream of junk cookies grow the map without bound.
	cur, found := v.cache[id]
	switch {
	case found && cur.revoked:
		// keep the revoke
	case !ok && !found && len(v.cache) >= maxCacheEntries:
		// refuse to cache the junk answer
	default:
		v.cache[id] = cacheEntry{
			accountID: accountID,
			valid:     ok,
			expires:   v.now().Add(v.ttl),
		}
	}
	v.mu.Unlock()
	return accountID, ok, nil
}

// MarkRevoked records id as revoked. It is authoritative immediately: all
// later Valid calls, from any goroutine, answer false. The caller is still
// responsible for writing the revocation to the database, which is what makes
// it survive a restart.
func (v *Validator) MarkRevoked(id string) {
	if id == "" {
		return
	}
	v.mu.Lock()
	v.cache[id] = cacheEntry{revoked: true}
	v.mu.Unlock()
}

// Forget drops any cached state for id, so the next Valid call asks lookup.
// The purge uses it when a row is deleted.
func (v *Validator) Forget(id string) {
	v.mu.Lock()
	delete(v.cache, id)
	v.mu.Unlock()
}

// SetClock replaces the clock. Tests use it to advance time without sleeping.
func (v *Validator) SetClock(now func() time.Time) {
	v.mu.Lock()
	v.now = now
	v.mu.Unlock()
}
