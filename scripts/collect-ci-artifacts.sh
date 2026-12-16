#!/usr/bin/env bash
# Collects failure artifacts for CI into OUTDIR (M7-02 R5):
#
#   - journalctl.log       journalctl -u tempest (when systemd/journald exist)
#   - test-output.log      the privileged test run ($CI_TEST_LOG)
#   - e2e-output.log       the end-to-end run ($CI_E2E_LOG)
#   - app-logs/            any *.log files found in grain state directories
#   - sandstorm.sqlite3    a consistent copy of the server database, scrubbed:
#                          secret settings redacted, session rows deleted
#   - README.txt           what is included and what was scrubbed
#
# The session key (<localstatedir>/sandstorm/session-key) is never copied, so
# the scrubbed database cannot be used to mint or decrypt session cookies.
#
# Usage: scripts/collect-ci-artifacts.sh OUTDIR
# Environment:
#   TEMPEST_LOCALSTATEDIR  default /usr/local/var/lib
#   CI_TEST_LOG            path to the privileged run log (optional)
#   CI_E2E_LOG             path to the e2e run log (optional)
#   JOURNAL_UNIT           systemd unit name, default tempest
#   SUDO_UID/SUDO_GID      when run through sudo, the output is chowned to the
#                          invoking user so the workflow can upload it
#
# Missing inputs are recorded in README.txt, not treated as errors: the
# script runs on failure paths where some files may not exist yet.

set -euo pipefail

if [ $# -ne 1 ]; then
    echo "usage: $0 OUTDIR" >&2
    exit 2
fi
out=$1
localstatedir=${TEMPEST_LOCALSTATEDIR:-/usr/local/var/lib}
sandstorm_dir="$localstatedir/sandstorm"
unit=${JOURNAL_UNIT:-tempest}
mkdir -p "$out"

notes=()

# 1. Journal / server logs.
if command -v journalctl >/dev/null 2>&1 &&
    journalctl -u "$unit" --no-pager -n 5000 >"$out/journalctl.log" 2>&1; then
    notes+=("journalctl.log: journalctl -u $unit (last 5000 lines, including any journalctl message)")
else
    rm -f "$out/journalctl.log"
    notes+=("journalctl.log: not collected (journalctl unavailable or unit $unit not found)")
fi

# 2. Test run logs (the test app's output goes to the server/test stderr).
if [ -n "${CI_TEST_LOG:-}" ] && [ -f "$CI_TEST_LOG" ]; then
    cp "$CI_TEST_LOG" "$out/test-output.log"
    notes+=("test-output.log: copy of $CI_TEST_LOG")
else
    notes+=("test-output.log: not collected (CI_TEST_LOG unset or missing)")
fi
if [ -n "${CI_E2E_LOG:-}" ] && [ -f "$CI_E2E_LOG" ]; then
    cp "$CI_E2E_LOG" "$out/e2e-output.log"
    notes+=("e2e-output.log: copy of $CI_E2E_LOG")
else
    notes+=("e2e-output.log: not collected (CI_E2E_LOG unset or missing)")
fi

# 3. Grain debug logs, if any were written beside the grain state.
if [ -d "$sandstorm_dir/grains" ]; then
    found=0
    while IFS= read -r -d '' logfile; do
        found=1
        mkdir -p "$out/app-logs"
        cp "$logfile" "$out/app-logs/$(basename "$(dirname "$logfile")")-$(basename "$logfile")"
    done < <(find "$sandstorm_dir/grains" -type f -name '*.log' -print0 2>/dev/null || true)
    if [ "$found" -eq 1 ]; then
        notes+=("app-logs/: *.log files found under $sandstorm_dir/grains")
    else
        notes+=("app-logs/: no *.log files under $sandstorm_dir/grains (the per-grain debug log is an in-memory ring and appears in the test output)")
    fi
else
    notes+=("app-logs/: no grain directory at $sandstorm_dir/grains")
fi

# 4. Database copy, scrubbed. Use Python's sqlite3 backup API so the copy is
# consistent even if something still holds the database open. Redact secret
# settings (the same *_SECRET/_PASSWORD/_KEY rule as settings.IsSecret,
# except *_PUBLIC_KEY) and delete session rows; the session key file is not
# read at all.
db="$sandstorm_dir/sandstorm.sqlite3"
if [ -f "$db" ]; then
    if python3 - "$db" "$out/sandstorm.sqlite3" <<'PY'
import sqlite3
import sys

src_path, dst_path = sys.argv[1], sys.argv[2]
src = sqlite3.connect(f"file:{src_path}?mode=ro", uri=True)
dst = sqlite3.connect(dst_path)
dst.execute("PRAGMA secure_delete = ON")
src.backup(dst)
src.close()

def is_secret(name):
    upper = name.upper()
    if upper.endswith("_PUBLIC_KEY"):
        return False
    return upper.endswith(("_SECRET", "_PASSWORD", "_KEY"))

tables = {row[0] for row in dst.execute(
    "SELECT name FROM sqlite_master WHERE type = 'table'")}
if "settings" in tables:
    for name, in dst.execute("SELECT name FROM settings").fetchall():
        if is_secret(name):
            dst.execute(
                "UPDATE settings SET value = ? WHERE name = ?",
                ("[REDACTED]", name),
            )
if "sessions" in tables:
    dst.execute("DELETE FROM sessions")
dst.commit()
# Rebuild the file so the replaced secret values and deleted session rows do
# not survive in free pages.
dst.execute("VACUUM")
dst.close()
PY
    then
        notes+=("sandstorm.sqlite3: consistent copy of $db; secret settings redacted, sessions deleted, session-key file not copied")
    else
        rm -f "$out/sandstorm.sqlite3"
        notes+=("sandstorm.sqlite3: copy failed (see the step log)")
    fi
else
    notes+=("sandstorm.sqlite3: not collected (no database at $db)")
fi

# 5. README so the artifact is self-describing.
{
    echo "CI failure artifacts"
    echo "===================="
    echo
    for note in "${notes[@]}"; do
        echo "- $note"
    done
    echo
    echo "The session key ($sandstorm_dir/session-key) is deliberately not included."
} >"$out/README.txt"

chmod -R u+rwX,go+rX "$out"
if [ -n "${SUDO_UID:-}" ] && [ -n "${SUDO_GID:-}" ]; then
    chown -R "${SUDO_UID}:${SUDO_GID}" "$out"
fi
echo "collect-ci-artifacts: wrote $out"
