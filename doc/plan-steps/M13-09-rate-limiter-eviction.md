# M13-09 - Make the rate limiter enforce limits at key capacity

Milestone: M13 - Security audit hardening
Plan item: M13.9 (audit finding 8)
Depends on: nothing
Blocks: nothing
Size: quarter of a day
Status: implemented

## Context

Security audit of commit `1efc46f` (2026-12-21). `rateLimiter` in
`internal/server/main/ratelimit.go:23-102` is a bounded sliding-window
limiter shared by guest-session creation, public-site and public-IP request
limits, admin SMTP tests, app email quota and API-token limits (initialised in
`server.go:333-352`). Its `Allow` method prunes expired entries when the map
reaches `maxRateLimiterKeys` (10,000), but if the map is still full it
returns `true` **without recording the attempt** (lines 66-73). Under a flood
of distinct keys (e.g. rotating client IPs against the public-site IP limit or
guest minting), every new request bypasses the limit instead of being
bounded, and existing tracked keys can still be bypassed once eviction of
expired entries happens? In short, the "fail open" design documented in the
comment is a deliberate availability tradeoff, but it also makes the limit
stop enforcing for new keys exactly during the abuse it is meant to slow.

Current tests: `TestRateLimiterPrunesExpiredKeys` in
`internal/server/main/anonymous_test.go:248-260`;
`TestPublicHostRateLimit` in `publish_test.go:272-289`;
`TestAnonymousSessionRateLimit` (same file/package) exercises the guest
limiter. No existing test asserts fail-open behavior (grep
`maxRateLimiterKeys` in `*_test.go`).

Line numbers are as of commit `1efc46f`.

## Goal

The tracked map stays bounded at a configured maximum, but `Allow` never
returns `true` without recording the hit. When the map is full after pruning
expired entries, the least-recently-active key is evicted to make room for
the new key; the new request is still counted and limited. The documented
contract and tests reflect the new eviction behavior.

## Requirements

R1. Give `rateLimiter` a `maxKeys int` field set by `newRateLimiter` to
   `maxRateLimiterKeys` (keep the constant). If `maxKeys <= 0`, treat it as
   `maxRateLimiterKeys`. Tests can construct a limiter and set a small
   `maxKeys` (or add an internal constructor) without changing production
   defaults.

R2. Rewrite the capacity branch in `Allow` (lines 66-73):

   - after `pruneAll(cutoff)`, if the map is still at/over `maxKeys`, evict
     the key whose last hit timestamp is oldest (scan `l.hits`; timestamps in
     each slice are non-decreasing, so compare `hits[len(hits)-1]`); delete
     that key; if the map only contains the new key? the new key is not yet
     inserted when the branch runs, so there is always an eviction candidate
     when the map is non-empty;
   - insert/append the new key's timestamp as usual and return `true`;
   - never return `true` without recording the attempt.

R3. Update the type's doc comment: state explicitly that the map is bounded
   by evicting the oldest key, that evicting can reset another key's window
   under deliberate key-cardinality pressure (accepted tradeoff), and that
   this is a speed bump, not an accounting system. Remove the "fail open"
   wording.

R4. Do not change limiter callers, window semantics, exact `limit`
   comparisons, or `SetClock`. Keep `Allow` thread-safe under `l.mu`; eviction
   scans the map while holding the lock.

R5. Any existing test that depended on len > maxKeys or fail-open must be
   updated; none is expected per the grep above. Add coverage for:
   - a full map evicts the oldest key and still records the new key;
   - the new key is limited normally on its second request;
   - an existing key at its limit still returns false before capacity
     handling (the limit check must remain first);
   - expired keys are pruned before any eviction (so a full map with expired
     entries does not evict a live key).

## Design

```go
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

    maxKeys := l.maxKeys
    if maxKeys <= 0 {
        maxKeys = maxRateLimiterKeys
    }
    if _, tracked := l.hits[key]; !tracked && len(l.hits) >= maxKeys {
        l.pruneAll(cutoff)
        if len(l.hits) >= maxKeys {
            l.evictOldestLocked()
        }
    }
    l.hits[key] = append(kept, now)
    return true
}
```

`evictOldestLocked` scans `l.hits`, skips/cleans empty slices defensively,
and deletes the key with the earliest last timestamp. Timestamps are appended
chronologically by `Allow`, so the last element is the most recent activity
for that key.

Why evict oldest rather than fail open: an attacker spraying unique keys can
still reset other keys by causing evictions, but each new key consumes one
allowed request, the map stays bounded, and the limit remains enforced for the
spraying key itself on its next request. Rotating keys is inherently outside
a per-key limiter's coverage; this change removes the global bypass where
every new key was unlimited.

## Steps

1. Add `maxKeys` to `rateLimiter`, set it in `newRateLimiter`, add
   `evictOldestLocked`, and update `Allow` in `ratelimit.go`.
2. Update the doc comment and any comments in callers that describe fail-open
   (grep `fail open` in `internal/server/main`).
3. Add tests in a new `internal/server/main/ratelimit_test.go` or beside
   `TestRateLimiterPrunesExpiredKeys` in `anonymous_test.go`; prefer a
   dedicated file if adding several.
4. Run the limiter and caller tests (guest/public/email/apitoken) and the
   full package suite.

## Tests

- `TestRateLimiterEvictsOldestKeyWhenFull`: `lim := newRateLimiter(1,
  time.Hour); lim.maxKeys = 2`; advance fake clock between `Allow("a")`,
  `Allow("b")`, `Allow("c")`. Assert `"c"` returns true, `len(lim.hits) == 2`,
  `"a"` is the evicted key (not present) and `"c"` is present. Also assert a
  second `Allow("c")` immediately returns false (the new key is still
  limited).
- `TestRateLimiterFullMapDoesNotBypassLimit`: with `maxKeys = 1`, first
  `Allow("a")` is true and a second `Allow("a")` is false (the limit check
  stays ahead of capacity handling); `Allow("b")` is true and evicts `"a"`;
  a second `Allow("b")` is false (the new key was recorded, not bypassed);
  `len(lim.hits) == 1`.
- `TestRateLimiterPrunesExpiredBeforeEviction`: fill to capacity, advance the
  clock beyond the window for the oldest key, then `Allow("new")`; the expired
  key is pruned (not counted against capacity) and a live key is not evicted.
- `TestRateLimiterExistingKeyAtLimitStillDenied`: fill `"a"` to its limit
  with the map not full, assert false; ensure capacity logic does not change
  it.
- Existing `TestRateLimiterPrunesExpiredKeys`, `TestPublicHostRateLimit`,
  `TestAnonymousSessionRateLimit` (or the equivalent guest limit test), and
  the email/SMTP limiter tests still pass with the same thresholds.

## Legacy import parity

No database schema or column change; importer and `M7-05a` parity table
untouched.

## Definition of done

- `gofmt -l internal/server/main/ratelimit.go` reports nothing.
- `go test ./internal/server/main/ -run 'TestRateLimiter|TestPublicHostRateLimit|TestAnonymous' -count=1`
  passes.
- `go test ./internal/server/main/ -count=1` passes.
- `make check` passes.

## Pitfalls

- Keep the limit check (`len(kept) >= limit`) before capacity handling, or a
  full map changes the response for an already-tracked over-limit key.
- `pruneAll` only deletes keys whose every timestamp is expired; a map of
  live keys stays full, which is what the eviction branch is for. Do not
  evict before pruning, or a live key may be dropped while an expired one
  remains.
- `l.hits[key][:0]` reuses the existing slice's backing array; when you evict
  and then append for the new key, ensure the iteration/slice aliasing is
  safe. Map entries for distinct keys have distinct slices; `pruneAll`
  reassigns each slice, so mutating `kept` before the capacity branch is the
  only alias in play.
- `maxKeys` is a struct field mutated only in tests; do not mutate it on a
  limiter concurrently in use. Tests that touch it must not be `t.Parallel`
  with other tests sharing the limiter (each test constructs its own).
- The limiter's mutex is held during `evictOldestLocked`'s scan; the map is
  at most 10k entries, so this is O(10k) only on a capacity miss, not every
  request. Do not add an external lock or allocate a sorted slice per call.
- `maxRateLimiterKeys` is also mentioned in comments/other docs; update
  wording in `ratelimit.go` and grep the plan/docs for "fail open" to avoid
  leaving a stale invariant.

## Implementation notes

- `rateLimiter` gained `maxKeys int`, set to `maxRateLimiterKeys` by
  `newRateLimiter`; `Allow` treats `maxKeys <= 0` as `maxRateLimiterKeys`.
  The capacity branch after `pruneAll` now calls `evictOldestLocked`, which
  scans `l.hits` under `l.mu`, deletes any empty slices defensively, and drops
  the key with the earliest last timestamp. The new key is then appended and
  recorded exactly like any other request, so no path returns `true` without
  recording the hit. The limit check (`len(kept) >= l.limit`) is still first.
- The type doc comment now states oldest-key eviction, the key-cardinality
  reset tradeoff, and that the limiter is a speed bump; the "fail open"
  wording is gone (the `grep` for "fail open" in `internal/server/main` and in
  the plan/docs finds it only in this step's historical Context/Design prose).
- Tests added in a new `internal/server/main/ratelimit_test.go`:
  `TestRateLimiterEvictsOldestKeyWhenFull`,
  `TestRateLimiterFullMapDoesNotBypassLimit`,
  `TestRateLimiterPrunesExpiredBeforeEviction`,
  `TestRateLimiterExistingKeyAtLimitStillDenied`. Existing
  `TestRateLimiterPrunesExpiredKeys`, `TestPublicHostRateLimit` and the
  anonymous/guest limit tests pass unchanged.
- RED proven by replacing the eviction call with the old fail-open
  `return true`: both capacity tests failed (no eviction, new key unrecorded);
  the file was restored byte-for-byte from a backup afterwards.
- DoD: `gofmt -l` clean, the targeted run and
  `go test ./internal/server/main/ -count=1 -timeout 30m` pass, and
  `make check` passes (Go suite, JS tests, e2e, doc-check, check-fixmes).
- Post-step line numbers in `internal/server/main/ratelimit.go`:
  `newRateLimiter` 36-48, `Allow` 49-84, `evictOldestLocked` 85-105,
  `pruneAll` 106-123, `SetClock` 124-128. No schema change, so the legacy
  importer and the `M7-05a` parity table are untouched.
