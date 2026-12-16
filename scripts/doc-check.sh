#!/usr/bin/env bash
# Check the operational and developer documentation against the code:
#
#   1. Every page required by doc/plan-steps/M5-08-operational-docs.md exists.
#   2. Every setting named in capnp/settings.capnp appears in doc/configure.md.
#   3. Every `tempest <subcommand>` invocation in the docs uses a subcommand
#      that `tempest --help` advertises (and for `tempest cert`, a known cert
#      subcommand).
#
# Usage: scripts/doc-check.sh [--tempest PATH]
# The binary defaults to _build/tempest (build it with `make build`), or an
# installed `tempest` on PATH if _build/tempest is absent.

set -euo pipefail

repo_root=$(cd "$(dirname "$0")/.." && pwd)
cd "$repo_root"

tempest_bin=""
if [ "${1:-}" = "--tempest" ]; then
    [ $# -ge 2 ] || { echo "doc-check: --tempest needs a path" >&2; exit 2; }
    tempest_bin=$2
elif [ -n "${TEMPEST_BIN:-}" ]; then
    tempest_bin=$TEMPEST_BIN
elif [ -x _build/tempest ]; then
    tempest_bin=./_build/tempest
elif command -v tempest >/dev/null 2>&1; then
    tempest_bin=$(command -v tempest)
else
    echo "doc-check: no tempest binary found; run 'make build' first (or pass --tempest PATH)" >&2
    exit 1
fi

if [ ! -x "$tempest_bin" ]; then
    echo "doc-check: $tempest_bin is not executable" >&2
    exit 1
fi

errors=0
fail() {
    echo "doc-check: $*" >&2
    errors=$((errors + 1))
}

# 1. Required pages.
required_pages=(
    doc/index.md
    doc/install.md
    doc/configure.md
    doc/demo.md
    doc/offline.md
    doc/tls.md
    doc/users.md
    doc/sharing.md
    doc/backup.md
    doc/upgrade.md
    doc/migrate-from-sandstorm.md
    doc/troubleshoot.md
    doc/hardening.md
    doc/develop/packaging.md
    doc/develop/debugging.md
    doc/develop/api-compat.md
    doc/develop/testing.md
    doc/develop/ci.md
    doc/develop/i18n.md
    doc/develop/accessibility.md
    mkdocs.yml
)
for page in "${required_pages[@]}"; do
    [ -f "$page" ] || fail "missing required page: $page"
done

# 2. Every adminSettings entry appears in doc/configure.md.
if [ -f capnp/settings.capnp ] && [ -f doc/configure.md ]; then
    settings=$(awk '
        /const adminSettings/ { in_list = 1; next }
        in_list && /^\];/ { in_list = 0; next }
        in_list && /name = "/ {
            line = $0
            sub(/.*name = "/, "", line)
            sub(/".*/, "", line)
            print line
        }
    ' capnp/settings.capnp)
    if [ -z "$settings" ]; then
        fail "could not extract any setting names from capnp/settings.capnp"
    fi
    while IFS= read -r name; do
        [ -n "$name" ] || continue
        if ! grep -q "\b${name}\b" doc/configure.md; then
            fail "setting ${name} from capnp/settings.capnp is missing from doc/configure.md"
        fi
    done <<< "$settings"
fi

# 3. Every command invocation in the docs names an advertised subcommand.
help_output=$("$tempest_bin" --help 2>/dev/null) || {
    echo "doc-check: failed to run '$tempest_bin --help'" >&2
    exit 1
}

valid_commands=$(printf '%s\n' "$help_output" | awk '
    /^Commands:/ { in_cmds = 1; next }
    in_cmds && /^  [a-z]/ { print $1 }
    in_cmds && /^$/ { in_cmds = 0 }
')
if [ -z "$valid_commands" ]; then
    fail "could not parse the command list from '$tempest_bin --help'"
fi
is_valid_command() {
    local cmd=$1
    case "$cmd" in
        --help|-h) return 0 ;;
    esac
    printf '%s\n' "$valid_commands" | grep -qx -- "$cmd"
}

# Collect markdown files: README + doc pages, excluding the historical
# plan-steps directory (it discusses commands and future work, not operator
# instructions).
doc_files=(README.md)
while IFS= read -r f; do
    doc_files+=("$f")
done < <(find doc -type f -name '*.md' -not -path 'doc/plan-steps/*' | sort)

# Extract `tempest <subcommand>` tokens from fenced code blocks and inline code
# spans. Prints "file:line:subcommand[:next]".
extracted=$(awk '
function clean(t) {
    gsub(/^[^A-Za-z0-9_.\/-]+/, "", t)
    gsub(/[^A-Za-z0-9_.\/-]+$/, "", t)
    return t
}
function scan(text, file, lineno,    arr, n, i, tok, j, cmd, nexttok) {
    n = split(text, arr, /[ \t]+/)
    for (i = 1; i <= n; i++) {
        tok = clean(arr[i])
        if (tok == "tempest" || tok ~ /\/tempest$/) {
            # `journalctl -u tempest` / `systemctl ... tempest` name the
            # service, not the CLI.
            if (i > 1 && clean(arr[i - 1]) == "-u") continue
            j = i + 1
            if (j > n) { continue }
            cmd = clean(arr[j])
            if (cmd == "") { continue }
            nexttok = ""
            if (j + 1 <= n) { nexttok = clean(arr[j + 1]) }
            print file ":" lineno ":" cmd ":" nexttok
            return
        }
    }
}
{
    line = $0
    if (line ~ /^```/) {
        if (!infence) {
            infence = 1
            lang = line
            sub(/^```[ \t]*/, "", lang)
            sub(/[ \t].*$/, "", lang)
        } else {
            infence = 0
            lang = ""
        }
        next
    }
    if (infence) {
        if (lang != "sh" && lang != "bash" && lang != "shell" && lang != "console") next
        sub(/^[ \t]+/, "", line)
        if (line ~ /^#/) next
        if (line ~ /^echo /) next
        scan(line, FILENAME, FNR)
    } else {
        rest = line
        while (match(rest, /`[^`]+`/)) {
            span = substr(rest, RSTART + 1, RLENGTH - 2)
            scan(span, FILENAME, FNR)
            rest = substr(rest, RSTART + RLENGTH)
        }
    }
}
' "${doc_files[@]}")

checked=0
if [ -n "$extracted" ]; then
    while IFS=: read -r file lineno cmd nexttok; do
        [ -n "$file" ] || continue
        checked=$((checked + 1))
        if ! is_valid_command "$cmd"; then
            fail "${file}:${lineno}: unknown tempest subcommand '${cmd}' (not in 'tempest --help')"
            continue
        fi
        if [ "$cmd" = cert ] && [ -n "$nexttok" ]; then
            case "$nexttok" in
                self-signed|show) ;;
                *)
                    fail "${file}:${lineno}: unknown 'tempest cert' subcommand '${nexttok}'"
                    ;;
            esac
        fi
    done <<< "$extracted"
fi

if [ "$errors" -ne 0 ]; then
    echo "doc-check: FAILED (${errors} error(s))" >&2
    exit 1
fi
echo "doc-check: OK (${checked} tempest command(s), required pages and settings checked)"
