#!/usr/bin/env bash
# Lint checks for CI: gofmt on tracked Go files, go vet on every package that
# builds on this host plus the GOOS=js wasm packages, golangci-lint (staticcheck,
# gosec, govet, misspell, revive, ...) over the same two package groups,
# shellcheck on scripts/*.sh, actionlint on .github/workflows, the bare-FIXME
# gate, the workflow supply-chain gate (M10-05) and govulncheck for known
# vulnerabilities. Expects generated capnp code to exist (the workflow runs
# ./configure --use-tinygo=false && make build first).
#
# Usage: scripts/ci-lint.sh
# Environment: CI (set by GitHub Actions: missing required tools fail),
#              GOVULNCHECK_OFFLINE=1 (skip govulncheck's vulnerability DB).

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

# 3. golangci-lint (staticcheck/gosec/govet/misspell/revive, .golangci.yml).
# CI always has it; locally warn and continue unless CI is set.
if command -v golangci-lint >/dev/null 2>&1; then
    golangci-lint run "${host_pkgs[@]}"
    GOOS=js GOARCH=wasm golangci-lint run ./internal/browser/... ./cmd/webui/
elif [ -n "${CI:-}" ]; then
    echo "ci-lint: golangci-lint is required in CI; run scripts/ci-install-tools.sh" >&2
    exit 1
else
    echo "ci-lint: golangci-lint not installed; skipping (run scripts/ci-install-tools.sh)" >&2
fi

# 4. Shell scripts.
if command -v shellcheck >/dev/null 2>&1; then
    shellcheck scripts/*.sh
else
    echo "ci-lint: shellcheck not installed; skipping (CI installs it)" >&2
fi

# 5. GitHub Actions workflows.
if command -v actionlint >/dev/null 2>&1; then
    if compgen -G '.github/workflows/*.yml' >/dev/null || compgen -G '.github/workflows/*.yaml' >/dev/null; then
        actionlint
    else
        echo "ci-lint: no .github/workflows files; skipping actionlint (hosted CI is postponed)" >&2
    fi
elif [ -n "${CI:-}" ]; then
    echo "ci-lint: actionlint is required in CI; run scripts/ci-install-tools.sh" >&2
    exit 1
else
    echo "ci-lint: actionlint not installed; skipping (run scripts/ci-install-tools.sh)" >&2
fi

# 6. Translation catalog: go generate must be a no-op and every key used by
# the shell or a server template must be in en.json (and vice versa).
(cd internal/browser/intl && go generate ./...)
if ! git diff --exit-code -- internal/browser/intl/locales/en.json; then
    echo "ci-lint: internal/browser/intl/locales/en.json is not normalized; run go generate ./internal/browser/intl/..." >&2
    exit 1
fi
go run ./internal/browser/intl/cmd/intlgen -root . -check

# 7. Bare-FIXME allowlist gate.
./scripts/check-fixmes.sh

# 8. Workflow supply-chain gate (pinned actions, Dependabot, privileged job
# gated off pull requests). Skipped while hosted CI workflows are postponed and
# the tree has no workflow files.
if compgen -G '.github/workflows/*.yml' >/dev/null || compgen -G '.github/workflows/*.yaml' >/dev/null; then
    ./scripts/check-workflows.sh
else
    echo "ci-lint: no .github/workflows files; skipping workflow supply-chain gate (hosted CI is postponed)" >&2
fi

# 9. Known vulnerabilities (govulncheck queries vuln.go.dev by default; set
# GOVULNCHECK_OFFLINE=1 to skip locally. CI never skips, even if the variable
# is set.
if [ "${GOVULNCHECK_OFFLINE:-0}" = "1" ] && [ -z "${CI:-}" ]; then
    echo "ci-lint: GOVULNCHECK_OFFLINE=1; skipping govulncheck" >&2
elif command -v govulncheck >/dev/null 2>&1; then
    govulncheck "${host_pkgs[@]}"
    GOOS=js GOARCH=wasm govulncheck ./internal/browser/... ./cmd/webui/
elif [ -n "${CI:-}" ]; then
    echo "ci-lint: govulncheck is required in CI; run scripts/ci-install-tools.sh" >&2
    exit 1
else
    echo "ci-lint: govulncheck not installed; skipping (run scripts/ci-install-tools.sh)" >&2
fi

echo "ci-lint: OK"
