#!/usr/bin/env bash
# Runs the privileged test suite strictly for CI: TEMPEST_PRIVILEGED_TESTS=1
# is required, verbose output is captured to a log (CI_TEST_LOG, default
# ${TMPDIR:-/tmp}/tempest-ci-test-output.log) and
# scripts/check-test-skips.sh fails the run if a sandbox-required test
# skipped. Without the env var the sandbox tests would skip and the suite
# would still exit 0, which is exactly what this wrapper prevents.
#
# Usage: scripts/run-privileged-tests.sh [go test flags...]
#
# Run it as the server user with the installed layout in place:
#   sudo -u sandstorm env TEMPEST_PRIVILEGED_TESTS=1 \
#       ./scripts/run-privileged-tests.sh -race

set -uo pipefail

if [ "${TEMPEST_PRIVILEGED_TESTS:-}" != "1" ]; then
    echo "run-privileged-tests: TEMPEST_PRIVILEGED_TESTS=1 is required: these tests start a real sandbox and must not silently skip (run 'make install' and execute as the server user)" >&2
    exit 2
fi

cd "$(dirname "$0")/.." || exit 1
log=${CI_TEST_LOG:-${TMPDIR:-/tmp}/tempest-ci-test-output.log}
mkdir -p "$(dirname "$log")"

./scripts/run-tests.sh -count=1 -v "$@" 2>&1 | tee "$log"
status=${PIPESTATUS[0]}

./scripts/check-test-skips.sh "$log" || status=1
exit "$status"
