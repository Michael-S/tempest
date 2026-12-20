#!/usr/bin/env bash
# Runs the JavaScript shell tests (internal/server/embed/jstest) with Node's
# built-in test runner. No npm install, bundler or external package is used.
#
# Exits 2 locally when node is missing; under CI it exits 1 so a misconfigured
# CI runner cannot silently skip the JS suite.
#
# Extra arguments (for example --test-name-pattern=...) are forwarded to node.

set -euo pipefail

cd "$(dirname "$0")/.." || exit 1

if ! command -v node >/dev/null 2>&1; then
    echo "run-js-tests: missing required dependency: node" >&2
    if [ -n "${CI:-}" ]; then
        exit 1
    fi
    exit 2
fi

exec node --test "$@" internal/server/embed/jstest
