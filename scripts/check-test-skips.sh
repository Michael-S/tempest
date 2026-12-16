#!/usr/bin/env bash
# Fails when a sandbox-required test skipped, or when no TestSandbox* test
# passed at all (so a filtered or accidentally empty run cannot look green).
#
# The sandbox suite (M0-08) skips instead of failing when the launcher is not
# installed with its file capabilities, the state directories are unwritable,
# cgroup v2 is missing or TEMPEST_PRIVILEGED_TESTS is unset. CI must not let
# that turn into a green run, so the privileged job runs the suite with -v,
# saves the output and calls this script.
#
# Usage: scripts/check-test-skips.sh LOGFILE
#
# TestProjectQuotaAssigned may skip legitimately on a filesystem without
# project quotas; only environment-related skips (or a TestSandbox*,
# TestCgroup*, TestMemoryLimit*, TestPidLimit* or
# TestWhoAmIShowsBridgeHeaders skip) are errors.

set -euo pipefail

if [ $# -ne 1 ]; then
    echo "usage: $0 LOGFILE" >&2
    exit 2
fi
log=$1
if [ ! -f "$log" ]; then
    echo "check-test-skips: log file $log does not exist" >&2
    exit 2
fi

awk '
function is_disallowed_name(name) {
    return name ~ /^Test(Sandbox|Cgroup|MemoryLimit|PidLimit|WhoAmIShowsBridgeHeaders)([^A-Za-z0-9_]|$)/
}
function is_environment_reason(text) {
    return text ~ /TEMPEST_PRIVILEGED_TESTS|sandbox launcher|cap_sys_admin|sandbox mount point|cannot use state directory|cgroup v2 is not available/
}
{
    if ($0 ~ /^=== RUN[ \t]+/) {
        name = $0
        sub(/^=== RUN[ \t]+/, "", name)
        sub(/[ \t].*$/, "", name)
        reason = ""
        next
    }
    if ($0 ~ /^[ \t]+.*\.go:[0-9]+:/) {
        reason = reason "\n    " $0
        next
    }
    if ($0 ~ /^[ \t]*--- SKIP: /) {
        skipped_name = $0
        sub(/^[ \t]*--- SKIP: /, "", skipped_name)
        sub(/[ \t].*$/, "", skipped_name)
        bad = is_disallowed_name(skipped_name) || is_environment_reason(reason)
        if (bad) {
            disallowed++
            printf "check-test-skips: disallowed SKIP: %s%s\n", skipped_name, reason > "/dev/stderr"
        }
        skips++
        reason = ""
        next
    }
    if ($0 ~ /^--- PASS: TestSandbox/) {
        sandbox_passes++
    }
}
END {
    if (disallowed > 0) {
        printf "check-test-skips: FAILED: %d sandbox-required test(s) skipped\n", disallowed > "/dev/stderr"
        exit 1
    }
    if (sandbox_passes == 0) {
        print "check-test-skips: FAILED: no TestSandbox* test passed; the privileged suite did not run" > "/dev/stderr"
        exit 1
    }
    printf "check-test-skips: OK (%d TestSandbox* passed, %d skip(s) allowed)\n", sandbox_passes, skips
}
' "$log"
