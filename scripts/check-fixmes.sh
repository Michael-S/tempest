#!/usr/bin/env bash
# TestNoBareFixmes (M6-06 R1): fail on FIXME / TODO(security) / XXX markers in
# Go and C sources unless the file is listed in scripts/fixme-allowlist.txt and
# the accepted risk is documented in doc/hardening.md.
#
# Usage: scripts/check-fixmes.sh [ROOT]
#
# Deliberately does not use git ls-files so it works on source tarballs and on
# a temporary test tree (TestNoBareFixmes).

set -euo pipefail

if [ $# -ge 1 ]; then
    root=$1
else
    root=$(cd "$(dirname "$0")/.." && pwd)
fi
cd "$root"

allowlist=scripts/fixme-allowlist.txt
hardening=doc/hardening.md

errors=0
fail() {
    echo "check-fixmes: $*" >&2
    errors=$((errors + 1))
}

if [ ! -f "$allowlist" ]; then
    fail "missing allowlist $allowlist"
fi
if [ ! -f "$hardening" ]; then
    fail "missing accepted-risk documentation $hardening"
fi

declare -A allowed=()
if [ -f "$allowlist" ]; then
    while IFS= read -r line; do
        line=${line%%#*}
        line=$(printf '%s' "$line" | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')
        [ -n "$line" ] || continue
        allowed["$line"]=1
        if [ -f "$hardening" ] && ! grep -qF -- "$line" "$hardening"; then
            fail "$line is in $allowlist but not documented in $hardening"
        fi
    done < "$allowlist"
fi

# Source files to scan: the same extensions R1 names plus headers/asm so the
# seccomp filter is covered too.
mapfile -t files < <(find . \
    \( -path ./.git -o -path ./_build -o -path ./doc/plan-steps -o -path ./node_modules \) -prune -o \
    -type f \( -name '*.go' -o -name '*.c' -o -name '*.h' -o -name '*.s' \) -print | sort)

pat='FIXME|TODO\(security\)|XXX'
declare -A seen=()
if [ "${#files[@]}" -gt 0 ]; then
    while IFS= read -r hit; do
        file=${hit%%:*}
        rest=${hit#*:}
        lineno=${rest%%:*}
        file=${file#./}
        if [ -n "${allowed[$file]:-}" ]; then
            seen["$file"]=1
        else
            fail "${file}:${lineno}: unlisted FIXME/TODO(security)/XXX marker; fix it or document an accepted risk in $hardening and add the path to $allowlist"
        fi
    done < <(grep -nHE "$pat" "${files[@]}" || true)
fi

for path in "${!allowed[@]}"; do
    if [ -z "${seen[$path]:-}" ]; then
        fail "$path is allowlisted in $allowlist but has no FIXME/TODO(security)/XXX marker any more; remove the stale entry"
    fi
done

if [ "$errors" -ne 0 ]; then
    echo "check-fixmes: FAILED (${errors} error(s))" >&2
    exit 1
fi
echo "check-fixmes: OK (no unlisted FIXME/TODO(security)/XXX; ${#allowed[@]} accepted-risk path(s) documented)"
