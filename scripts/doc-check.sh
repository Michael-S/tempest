#!/usr/bin/env bash
# Check the operational and developer documentation against the code:
#
#   1. Every required operator and developer page exists.
#   2. Every setting named in capnp/settings.capnp appears in doc/configure.md.
#   3. Every `tempest <subcommand>` invocation in the docs uses a subcommand
#      that `tempest --help` advertises (and for `tempest cert`, a known cert
#      subcommand).
#   4. Every `spk <subcommand>` in the docs exists (`spk --help` from Tempest's
#      built/installed spk when available, otherwise a spk on PATH, otherwise
#      the built-in list of Tempest spk subcommands).
#   5. Every `make <target>` in the docs names a target in this repository's
#      Makefile (plus bpf_asm, which doc/install.md builds in the Linux kernel
#      source tree).
#   6. Every repository-relative path in an inline code span or shell block
#      (cmd/, doc/, internal/, pkg/, scripts/, c/, capnp/, .github/) exists.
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
    doc/develop/sandbox.md
    doc/develop/api-compat.md
    doc/develop/testing.md
    doc/develop/ci.md
    doc/develop/i18n.md
    doc/develop/accessibility.md
    CONTRIBUTING.md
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

# 4. spk subcommands. Prefer Tempest's own spk (built beside tempest or in
# _build), then a spk on PATH, otherwise fall back to the list of subcommands
# Tempest's spk ships, so the check still runs on a host without it (and a typo
# still fails). Putting Tempest's spk first keeps a Sandstorm spk on PATH from
# hiding a command Tempest added (such as query).
spk_valid_commands="dev getkey init keygen listkeys pack publish query unpack verify"
spk_bin=""
if [ -n "${SPK_BIN:-}" ]; then
    spk_bin=$SPK_BIN
elif [ -x _build/spk ]; then
    spk_bin=./_build/spk
elif [ -x "$(dirname "$tempest_bin")/spk" ]; then
    spk_bin="$(dirname "$tempest_bin")/spk"
elif command -v spk >/dev/null 2>&1; then
    spk_bin=$(command -v spk)
fi
if [ -n "$spk_bin" ] && [ -x "$spk_bin" ]; then
    spk_help_output=$("$spk_bin" --help 2>/dev/null) || spk_help_output=""
    if [ -n "$spk_help_output" ]; then
        parsed_spk=$(printf '%s\n' "$spk_help_output" | awk '
            /^Commands:/ { in_cmds = 1; next }
            in_cmds && /^  [a-z]/ { print $1 }
            in_cmds && /^$/ { in_cmds = 0 }
        ')
        if [ -n "$parsed_spk" ]; then
            spk_valid_commands=$(printf '%s\n' "$parsed_spk" | tr '\n' ' ')
        fi
    fi
fi
is_valid_spk_subcommand() {
    local cmd=$1 candidate
    case "$cmd" in
        help|--help|-h) return 0 ;;
    esac
    # spk_valid_commands is a space-separated list. Match it in-shell so no
    # pipeline (and its SIGPIPE-under-pipefail race) is involved.
    for candidate in $spk_valid_commands; do
        [ "$candidate" = "$cmd" ] && return 0
    done
    return 1
}

# 5. make targets from this repository's Makefile.
make_valid_targets=$(awk '
    /^\.[A-Za-z]/ { next }
    /^[A-Za-z0-9_.-]+([ \t]+[A-Za-z0-9_.-]+)*[ \t]*:/ {
        line = $0
        sub(/:.*/, "", line)
        n = split(line, a, /[ \t]+/)
        for (i = 1; i <= n; i++) print a[i]
    }
' Makefile)
if [ -z "$make_valid_targets" ]; then
    fail "could not parse any targets from Makefile"
fi
# bpf_asm is built from the Linux kernel source tree in doc/install.md, not by
# this Makefile.
make_valid_targets="${make_valid_targets}"$'\n'"bpf_asm"
is_valid_make_target() {
    grep -qx -- "$1" <<< "$make_valid_targets"
}

# 6. Token check pass over the same markdown corpus: spk subcommands, make
# targets and repository-relative paths.
token_records=$(awk '
function clean(t) {
    gsub(/^[^A-Za-z0-9_.\/-]+/, "", t)
    gsub(/[^A-Za-z0-9_.\/:#*-]+$/, "", t)
    return t
}
function check_path(tok, file, lineno,    p) {
    p = tok
    sub(/^\.\//, "", p)
    sub(/:[0-9]+(-[0-9]+)?$/, "", p)
    sub(/#.*$/, "", p)
    if (p ~ /^(cmd|doc|internal|pkg|scripts|c|capnp|\.github)\// &&
        p !~ /[<>{}$?*]/ && p !~ /\.\.\./ && p !~ /:/) {
        print file "\t" lineno "\tpath\t" p "\t"
    }
}
function scan_tokens(text, file, lineno,    arr, n, i, tok, nexttok) {
    n = split(text, arr, /[ \t]+/)
    for (i = 1; i <= n; i++) {
        tok = clean(arr[i])
        if (tok == "") continue
        if (tok == "spk" || tok == "./spk" || tok ~ /\/spk$/) {
            if (i < n) {
                nexttok = clean(arr[i + 1])
                if (nexttok != "" && nexttok !~ /^-/) {
                    print file "\t" lineno "\tspk\t" nexttok "\t"
                }
            }
            continue
        }
        if (tok == "make") {
            if (i < n) {
                nexttok = clean(arr[i + 1])
                if (nexttok != "" && nexttok !~ /^-/ && nexttok !~ /=/) {
                    print file "\t" lineno "\tmake\t" nexttok "\t"
                }
            }
            continue
        }
        check_path(tok, file, lineno)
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
        scan_tokens(line, FILENAME, FNR)
    } else {
        rest = line
        while (match(rest, /`[^`]+`/)) {
            span = substr(rest, RSTART + 1, RLENGTH - 2)
            scan_tokens(span, FILENAME, FNR)
            rest = substr(rest, RSTART + RLENGTH)
        }
    }
}
' "${doc_files[@]}")

referenced_checked=0
if [ -n "$token_records" ]; then
    while IFS=$'\t' read -r file lineno kind value _; do
        [ -n "$file" ] || continue
        referenced_checked=$((referenced_checked + 1))
        case "$kind" in
            spk)
                is_valid_spk_subcommand "$value" ||
                    fail "${file}:${lineno}: unknown spk subcommand '${value}'"
                ;;
            make)
                is_valid_make_target "$value" ||
                    fail "${file}:${lineno}: unknown make target '${value}'"
                ;;
            path)
                [ -e "$value" ] ||
                    fail "${file}:${lineno}: referenced path does not exist: ${value}"
                ;;
        esac
    done <<< "$token_records"
fi

if [ "$errors" -ne 0 ]; then
    echo "doc-check: FAILED (${errors} error(s))" >&2
    exit 1
fi
echo "doc-check: OK (${checked} tempest command(s), ${referenced_checked} spk/make/path reference(s), required pages and settings checked)"
