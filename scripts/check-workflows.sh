#!/usr/bin/env bash
# Supply-chain gate for .github/workflows/*.yml (M10-05):
#   - every uses: line is pinned to a full 40-hex commit SHA, with an optional
#     trailing "# version" comment; a repo-relative ./ action is accepted only
#     when the path exists in the tree;
#   - .github/dependabot.yml exists and tracks both gomod and github-actions;
#   - the privileged job in ci.yml is gated to push/workflow_dispatch so
#     untrusted pull-request code never runs on the self-hosted runner.
#
# Usage: scripts/check-workflows.sh [ROOT]
#
# Deliberately does not depend on actionlint (M10-06) or the network.

set -euo pipefail

if [ $# -ge 1 ]; then
    root=$1
else
    root=$(cd "$(dirname "$0")/.." && pwd)
fi
cd "$root"

errors=0
fail() {
    echo "check-workflows: $*" >&2
    errors=$((errors + 1))
}

workflows=()
for f in .github/workflows/*.yml; do
    [ -e "$f" ] || continue
    workflows+=("$f")
done
if [ "${#workflows[@]}" -eq 0 ]; then
    fail "no workflow files found under .github/workflows/"
fi

checked=0
for wf in "${workflows[@]}"; do
    while IFS= read -r hit; do
        lineno=${hit%%:*}
        line=${hit#*:}
        target=$(printf '%s\n' "$line" |
            sed -E 's/^[[:space:]]*(-[[:space:]]+)?uses:[[:space:]]*//; s/[[:space:]]+#.*$//; s/[[:space:]]+$//')
        if [[ "$target" == ./* ]]; then
            if [ ! -e "$target" ]; then
                fail "${wf}:${lineno}: local action ${target} does not exist"
            fi
        elif [[ ! "$target" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+@[0-9a-f]{40}$ ]]; then
            fail "${wf}:${lineno}: uses: ${target} is not pinned to a 40-hex commit SHA (owner/repo@<sha> # vX.Y.Z)"
        fi
        checked=$((checked + 1))
    done < <(grep -nE '^[[:space:]]*(-[[:space:]]+)?uses:' "$wf" || true)
done

dependabot=.github/dependabot.yml
if [ ! -f "$dependabot" ]; then
    fail "missing ${dependabot}"
else
    for ecosystem in gomod github-actions; do
        if ! grep -qE "^[[:space:]]*(-[[:space:]]+)?package-ecosystem:[[:space:]]*[\"']?${ecosystem}[\"']?[[:space:]]*$" "$dependabot"; then
            fail "${dependabot} has no ${ecosystem} update entry"
        fi
    done
fi

ci=.github/workflows/ci.yml
if [ ! -f "$ci" ]; then
    fail "missing ${ci}"
else
    guard_found=$(awk '
        /^  [A-Za-z0-9_-]+:[[:space:]]*$/ {
            in_priv = ($0 ~ /^  privileged:[[:space:]]*$/)
            next
        }
        in_priv && $0 == "    if: github.event_name == '\''push'\'' || github.event_name == '\''workflow_dispatch'\''" {
            found = 1
        }
        END { print found + 0 }
    ' "$ci")
    if [ "$guard_found" != 1 ]; then
        fail "privileged job in ${ci} lacks the pull_request guard: if: github.event_name == 'push' || github.event_name == 'workflow_dispatch'"
    fi
fi

if [ "$errors" -ne 0 ]; then
    echo "check-workflows: FAILED (${errors} error(s))" >&2
    exit 1
fi
echo "check-workflows: OK (${checked} uses: line(s) pinned, ${#workflows[@]} workflow(s), dependabot configured, privileged job gated)"
