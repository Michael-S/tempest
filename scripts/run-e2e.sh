#!/usr/bin/env bash
# Runs the end-to-end journey suite (M7-01a) against the real server in
# process: real HTTP routes, real capnp-over-websocket shell API, real SQLite
# database and temporary data directories. The sandboxed app itself is an
# in-process test double; the privileged sandbox suite is separate
# (TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh).
#
# Requires _build/test-app.spk: `make test-app` produces it (CI and
# `make check` do this). Extra arguments are passed to `go test`.

set -uo pipefail

cd "$(dirname "$0")/.."

if [ ! -f _build/test-app.spk ]; then
    echo "run-e2e: _build/test-app.spk is missing; run 'make test-app' first" >&2
    exit 1
fi

# Record any sandbox launcher processes that exist before the run so a
# developer's unrelated dev server cannot fail the leak check; only new
# processes count as a leak.
before=$(pgrep -u "$(id -u)" -f tempest-sandbox-launcher 2>/dev/null || true)

go test -count=1 -timeout 5m "$@" ./internal/e2e/...
status=$?

after=$(pgrep -u "$(id -u)" -f tempest-sandbox-launcher 2>/dev/null || true)
leaked=$(comm -13 \
    <(printf '%s\n' "$before" | sed '/^$/d' | sort) \
    <(printf '%s\n' "$after" | sed '/^$/d' | sort))
if [ -n "$leaked" ]; then
    echo "run-e2e: leaked tempest-sandbox-launcher processes:" >&2
    echo "$leaked" >&2
    exit 1
fi

exit "$status"
