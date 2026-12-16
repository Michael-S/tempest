#!/usr/bin/env bash
# Lint checks for CI (M7-02 R1): gofmt on tracked Go files, go vet on every
# package that builds on this host plus the GOOS=js wasm packages, shellcheck
# on scripts/*.sh, the bare-FIXME gate and the workflow supply-chain gate
# (M10-05). Expects generated capnp code to
# exist (the workflow runs ./configure --use-tinygo=false && make build first).
#
# Usage: scripts/ci-lint.sh

set -euo pipefail

cd "$(dirname "$0")/.."

# 1. gofmt: generated Go (internal/config/config.go, *.capnp.go) is formatted
# by its generator, so the whole tree must be gofmt-clean.
unformatted=$(gofmt -l .)
if [ -n "$unformatted" ]; then
    echo "ci-lint: these Go files are not gofmt-clean:" >&2
    printf '%s\n' "$unformatted" >&2
    exit 1
fi

# 2. go vet. Do not use ./...: cmd/webui imports internal/browser, which only
# builds for GOOS=js; vet the host packages and the wasm packages separately.
host_pkgs=(
    ./internal/server/...
    ./internal/common/...
    ./internal/make/...
    ./pkg/...
    ./cmd/tempest/...
    ./cmd/tempest-grain-agent/...
    ./cmd/tempest-make-invite/...
    ./cmd/tempest-make-user/...
    ./cmd/tempest-release-key/...
    ./cmd/sandstorm-import-tool/...
    ./cmd/test-app/...
)
go vet "${host_pkgs[@]}"
GOOS=js GOARCH=wasm go vet ./internal/browser/... ./cmd/webui/

# 3. Shell scripts.
if command -v shellcheck >/dev/null 2>&1; then
    shellcheck scripts/*.sh
else
    echo "ci-lint: shellcheck not installed; skipping (CI installs it)" >&2
fi

# 4. Translation catalog: go generate must be a no-op and every key used by
# the shell or a server template must be in en.json (and vice versa).
(cd internal/browser/intl && go generate ./...)
if ! git diff --exit-code -- internal/browser/intl/locales/en.json; then
    echo "ci-lint: internal/browser/intl/locales/en.json is not normalized; run go generate ./internal/browser/intl/..." >&2
    exit 1
fi
go run ./internal/browser/intl/cmd/intlgen -root . -check

# 5. Bare-FIXME allowlist gate.
./scripts/check-fixmes.sh

# 6. Workflow supply-chain gate (pinned actions, Dependabot, privileged job
# gated off pull requests).
./scripts/check-workflows.sh

echo "ci-lint: OK"
