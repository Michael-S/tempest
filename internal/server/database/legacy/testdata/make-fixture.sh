#!/usr/bin/env bash
# Regenerates the deterministic Sandstorm snapshot fixture for the legacy
# importer tests (M7-05a): testdata/snapshot/ (length-prefixed BSON collection
# files) and testdata/apps/ (unpacked package manifests).
#
# The output is byte-for-byte reproducible; run this from anywhere and commit
# any diff it produces.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../../../../.." && pwd)"
cd "$repo"

exec go run ./internal/server/database/legacy/fixturegen/cmd/make-fixture \
	-snapshot-dir "$here/snapshot" \
	-apps-dir "$here/apps"
