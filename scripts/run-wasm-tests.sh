#!/usr/bin/env bash
# Runs the wasm-only shell tests (internal/browser/main and cmd/webui) under
# Node using Go's wasm exec wrapper. Requires node on PATH and a Go toolchain
# that ships go_js_wasm_exec (lib/wasm on Go 1.27+, misc/wasm on older Go).
#
# Exits 2 locally when node or the wrapper is missing; under CI it exits 1 so
# a misconfigured CI runner cannot silently skip the wasm suite.
#
# Any extra arguments are forwarded to `go test`.

set -euo pipefail

cd "$(dirname "$0")/.." || exit 1

goroot=$(go env GOROOT)
wrapper=""
for candidate in \
    "$goroot/lib/wasm/go_js_wasm_exec" \
    "$goroot/misc/wasm/go_js_wasm_exec"; do
    if [ -f "$candidate" ]; then
        wrapper=$candidate
        break
    fi
done

missing=""
if [ -z "$wrapper" ]; then
    missing="Go wasm exec wrapper (checked $goroot/lib/wasm/go_js_wasm_exec and $goroot/misc/wasm/go_js_wasm_exec)"
fi
if ! command -v node >/dev/null 2>&1; then
    missing="${missing:+$missing and }node"
fi
if [ -n "$missing" ]; then
    echo "run-wasm-tests: missing required dependency: $missing" >&2
    if [ -n "${CI:-}" ]; then
        exit 1
    fi
    exit 2
fi

# The Go wasm loader has a 12 KiB limit on argv plus environment. A developer
# shell (LS_COLORS, toolchain and agent variables) can exceed it, so run the
# test binary with a minimal environment; the shell tests need no more.
GOOS=js GOARCH=wasm go test -exec="env -i HOME='$HOME' PATH='$PATH' TMPDIR='${TMPDIR:-/tmp}' '$wrapper'" "$@" \
    ./internal/browser/main \
    ./cmd/webui
