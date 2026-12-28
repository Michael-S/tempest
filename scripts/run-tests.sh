#!/usr/bin/env bash
# Runs the test suite, adding any arguments as extra flags to `go test`.
# Takes care of passing paths.
#
# Annoyingly, we can't just do `go test ./...`, because that will pull in
# frontend code that doesn't build if GOOS != js.

set -euo pipefail

cd "$(dirname "$0")/.." || exit 1
go test "$@" \
	./internal/server/... \
	./internal/common/... \
	./internal/browser/intl/... \
	./internal/make/... \
	./pkg/... \
	./cmd/tempest/... \
	./cmd/tempest-make-invite/... \
	./cmd/tempest-dev-login/... \
	./cmd/tempest-release-key/... \
	./cmd/spk/...
