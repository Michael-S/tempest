#!/usr/bin/env bash
# Measures host-test statement coverage over the same package list as
# scripts/run-tests.sh and compares it against scripts/coverage-baseline.txt.
#
# Usage:
#   ./scripts/coverage.sh [--update-baseline] [--check-file PROFILE] [go test args...]
#
# Without --check-file the host test suite is run with
# -covermode=atomic -coverprofile=_build/coverage.out (extra arguments are
# forwarded to `go test`, e.g. -race). With --check-file, an existing profile
# (for example from CI's run-tests.sh call) is measured instead of running the
# tests again.
#
# The baseline is one percentage number in scripts/coverage-baseline.txt.
# --update-baseline rewrites it from the measured total. A run fails when the
# total is more than COVERAGE_SLACK (default 1.0) percentage points below the
# committed baseline; an increase is printed but never updates the baseline
# automatically.
#
# The e2e suite (internal/e2e) and the JavaScript shell tests are not included.

set -euo pipefail

cd "$(dirname "$0")/.." || exit 1

baseline_file=scripts/coverage-baseline.txt
profile=_build/coverage.out
update_baseline=0
check_file=""
extra_args=()

usage() {
    sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
}

while [ $# -gt 0 ]; do
    case "$1" in
        --update-baseline)
            update_baseline=1
            shift
            ;;
        --check-file)
            if [ $# -lt 2 ]; then
                echo "coverage: --check-file needs a profile path" >&2
                exit 2
            fi
            check_file=$2
            shift 2
            ;;
        --check-file=*)
            check_file=${1#--check-file=}
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            extra_args+=("$1")
            shift
            ;;
    esac
done

if [ -n "$check_file" ]; then
    profile=$check_file
    if [ ! -f "$profile" ]; then
        echo "coverage: profile not found: $profile" >&2
        exit 2
    fi
else
    mkdir -p "$(dirname "$profile")"
    rm -f "$profile"
    go test ${extra_args[@]+"${extra_args[@]}"} \
        -covermode=atomic -coverprofile="$profile" \
        ./internal/server/... \
        ./internal/common/... \
        ./internal/browser/intl/... \
        ./internal/make/... \
        ./pkg/... \
        ./cmd/tempest/... \
        ./cmd/tempest-make-invite/... \
        ./cmd/tempest-dev-login/... \
        ./cmd/tempest-release-key/...
fi

total=$(go tool cover -func="$profile" | awk '/^total:/ { gsub(/%/, "", $NF); printf "%.1f", $NF }')
if [ -z "$total" ]; then
    echo "coverage: could not read a total from $profile" >&2
    exit 1
fi

if [ "$update_baseline" -eq 1 ]; then
    {
        printf '# Host unit-test statement coverage baseline (percent, one decimal).\n'
        printf '# Measured over the scripts/run-tests.sh package list (no e2e, no wasm).\n'
        printf '# Update with: ./scripts/coverage.sh --update-baseline\n'
        printf '%s\n' "$total"
    } >"$baseline_file"
    echo "coverage: wrote baseline ${total}% to $baseline_file"
    exit 0
fi

if [ ! -f "$baseline_file" ]; then
    echo "coverage: missing baseline file $baseline_file (create it with --update-baseline)" >&2
    exit 2
fi

baseline=$(awk '!/^[[:space:]]*#/ && NF { v=$1 } END { print v }' "$baseline_file")
if ! [[ "$baseline" =~ ^[0-9]+(\.[0-9]+)?$ ]]; then
    echo "coverage: baseline file $baseline_file does not contain a numeric total" >&2
    exit 2
fi

slack=${COVERAGE_SLACK:-1.0}
if ! [[ "$slack" =~ ^[0-9]+(\.[0-9]+)?$ ]]; then
    echo "coverage: COVERAGE_SLACK must be a non-negative number, got '$slack'" >&2
    exit 2
fi

echo "coverage: total ${total}% (baseline ${baseline}%, slack ${slack})"

awk -v total="$total" -v base="$baseline" -v slack="$slack" '
    BEGIN {
        if (total + 0 < base + 0 - slack + 0) {
            printf "coverage: FAIL: %.1f%% is below the baseline %.1f%% minus slack %.1f\n", total, base, slack > "/dev/stderr"
            exit 1
        }
        if (total + 0 > base + 0) {
            printf "coverage: coverage increased to %.1f%% (baseline %.1f%%); run --update-baseline to raise the floor\n", total, base
        }
        exit 0
    }
'
