#!/usr/bin/env bash
# Runs the end-to-end journey suite (M7-01a/M7-01b) against the real server in
# process: real HTTP routes, real capnp-over-websocket shell API, real SQLite
# database and temporary data directories. The sandboxed app itself is an
# in-process test double for the core journeys; the privileged sandbox suite
# is separate (TEMPEST_PRIVILEGED_TESTS=1 ./scripts/run-tests.sh).
#
# Requires _build/test-app.spk and _build/test-app-v2.spk: `make test-app`
# produces both (CI and `make check` do this). Extra arguments are passed to
# `go test`.
#
# With -apps (or --apps) the script runs only the opt-in real-app smoke tests
# (EtherCalc, Davros, Wekan, ttrss) from internal/e2e/apps_test.go. They need
# TEMPEST_APPS_DIR to contain the four .spk files (case-insensitive names:
# ethercalc.spk, davros.spk, wekan.spk, ttrss.spk) and a host that can run the
# real sandbox (TEMPEST_PRIVILEGED_TESTS=1 plus an installed launcher; see
# doc/develop/testing.md). Missing packages or unset variables are an error
# here so the run cannot turn into a silent all-skipped green.

set -uo pipefail

cd "$(dirname "$0")/.." || exit 1

apps=0
args=()
for arg in "$@"; do
    case "$arg" in
        -apps|--apps) apps=1 ;;
        *) args+=("$arg") ;;
    esac
done

if [ "$apps" -eq 1 ]; then
    if [ -z "${TEMPEST_APPS_DIR:-}" ]; then
        echo "run-e2e: -apps needs TEMPEST_APPS_DIR set to the directory holding the real-app .spk files" >&2
        exit 1
    fi
    if [ "${TEMPEST_PRIVILEGED_TESTS:-}" != "1" ]; then
        echo "run-e2e: -apps runs the real sandbox; run 'make install' and set TEMPEST_PRIVILEGED_TESTS=1" >&2
        exit 1
    fi
    for app in ethercalc davros wekan ttrss; do
        if ! find "$TEMPEST_APPS_DIR" -maxdepth 1 -type f -iname "$app.spk" | grep -q .; then
            echo "run-e2e: $TEMPEST_APPS_DIR has no $app.spk; see doc/develop/testing.md for how to fetch the real-app packages" >&2
            exit 1
        fi
    done
fi

if [ "$apps" -eq 0 ]; then
    if [ ! -f _build/test-app.spk ]; then
        echo "run-e2e: _build/test-app.spk is missing; run 'make test-app' first" >&2
        exit 1
    fi
    if [ ! -f _build/test-app-v2.spk ]; then
        echo "run-e2e: _build/test-app-v2.spk is missing; run 'make test-app' first" >&2
        exit 1
    fi
fi

# Record any sandbox launcher processes that exist before the run so a
# developer's unrelated dev server cannot fail the leak check; only new
# processes count as a leak.
before=$(pgrep -u "$(id -u)" -f tempest-sandbox-launcher 2>/dev/null || true)

if [ "$apps" -eq 1 ]; then
    # -v keeps each SKIP line visible; the -run filter is an exact alternation
    # so the child-process gate test is not swept in. TEMPEST_APPS_REQUIRED
    # makes an unavailable sandbox a failure instead of a skip, so -apps
    # cannot report a green all-skipped run.
    TEMPEST_APPS_REQUIRED=1 go test -count=1 -timeout 20m -v \
        -run '^(TestRealAppEtherCalc|TestRealAppDavros|TestRealAppWekan|TestRealAppTTRSS)$' \
        ${args[@]+"${args[@]}"} ./internal/e2e/...
else
    go test -count=1 -timeout 5m ${args[@]+"${args[@]}"} ./internal/e2e/...
fi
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
