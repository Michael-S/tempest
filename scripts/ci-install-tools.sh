#!/usr/bin/env bash
# Installs the CI build toolchain into TEMPEST_CI_PREFIX (default ~/.local):
#
#   - Go 1.27.5 (the go.mod version)
#   - capnpc-go matching capnproto.org/go/capnp/v3 in go.mod
#   - spk and the Sandstorm package.capnp schemas (Sandstorm bundle build 308)
#   - bpf_asm, built from the Linux 6.3.1 source tree (only on a cache miss)
#   - golangci-lint, actionlint and govulncheck (the lint job; both modes)
#
# The GitHub-hosted jobs run it with the default prefix and cache the result.
# doc/develop/ci.md uses it to provision the self-hosted privileged VM with
# TEMPEST_CI_PREFIX=/usr/local. bpf_asm is built outside the other tools so
# its cache can be keyed by kernel release (it is the slow one).
#
# Usage: scripts/ci-install-tools.sh [--minimal]
#   --minimal   skip spk (the lint job only needs the Go toolchain)
#
# When GITHUB_PATH/GITHUB_ENV are set, the PATH directories and
# SANDSTORM_INCLUDE are written there for the following steps; otherwise the
# values to export are printed.

set -euo pipefail

minimal=0
for arg in "$@"; do
    case "$arg" in
        --minimal) minimal=1 ;;
        -h|--help)
            sed -n '2,/^$/p' "$0"
            exit 0
            ;;
        *)
            echo "ci-install-tools: unknown argument: $arg" >&2
            exit 2
            ;;
    esac
done

repo_root=$(cd "$(dirname "$0")/.." && pwd)
prefix=${TEMPEST_CI_PREFIX:-$HOME/.local}
mkdir -p "$prefix/bin" "$prefix/ci-bpf"

# Tempest builds and runs on x86_64 and arm64/aarch64 Linux. Map uname to the
# release archive names used by Go and the lint tools.
case "$(uname -m)" in
    x86_64|amd64)
        go_arch=amd64
        golangci_arch=amd64
        actionlint_arch=amd64
        sandstorm_bundle_supported=1
        ;;
    aarch64|arm64)
        go_arch=arm64
        golangci_arch=arm64
        actionlint_arch=arm64
        # The Sandstorm bundle (compatibility spk, schemas, and the x86_64
        # sandstorm-http-bridge) is amd64-only.
        sandstorm_bundle_supported=0
        ;;
    *)
        echo "ci-install-tools: unsupported architecture $(uname -m); supported: x86_64, arm64" >&2
        exit 1
        ;;
esac

GO_VERSION=1.27.5
SANDSTORM_BUNDLE_BUILD=308
LINUX_SOURCE_VERSION=6.3.1
GOLANGCI_LINT_VERSION=2.16.0
ACTIONLINT_VERSION=1.7.12
GOVULNCHECK_VERSION=1.11.0

tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT

fetch() {
    local url=$1
    local file=$2
    curl -fsSL --retry 3 --retry-delay 2 -o "$file" "$url"
}

# Go toolchain.
go_dir="$prefix/go"
if [ ! -x "$go_dir/bin/go" ] ||
    ! "$go_dir/bin/go" version | grep -q "go${GO_VERSION} "; then
    echo "ci-install-tools: installing Go $GO_VERSION"
    rm -rf "$go_dir"
    fetch "https://go.dev/dl/go${GO_VERSION}.linux-${go_arch}.tar.gz" "$tmpdir/go.tar.gz"
    tar -xzf "$tmpdir/go.tar.gz" -C "$prefix"
fi
export PATH="$go_dir/bin:$PATH"

# capnpc-go must match the capnp module pinned in go.mod.
capnp_version=$(awk '$1 == "capnproto.org/go/capnp/v3" { print $2; exit }' "$repo_root/go.mod")
if [ -z "$capnp_version" ]; then
    echo "ci-install-tools: cannot read capnproto.org/go/capnp/v3 version from go.mod" >&2
    exit 1
fi
if [ ! -x "$prefix/bin/capnpc-go" ] ||
    ! go version -m "$prefix/bin/capnpc-go" 2>/dev/null |
    grep -q "capnproto.org/go/capnp/v3[[:space:]]\+${capnp_version}"; then
    echo "ci-install-tools: installing capnpc-go $capnp_version"
    GOBIN="$prefix/bin" go install "capnproto.org/go/capnp/v3/capnpc-go@${capnp_version}"
fi

# golangci-lint (official release tarball; it bundles staticcheck, gosec,
# govet, misspell and friends behind the repository's .golangci.yml).
if [ ! -x "$prefix/bin/golangci-lint" ] ||
    ! "$prefix/bin/golangci-lint" version 2>/dev/null |
    grep -q "version ${GOLANGCI_LINT_VERSION} "; then
    echo "ci-install-tools: installing golangci-lint $GOLANGCI_LINT_VERSION"
    fetch "https://github.com/golangci/golangci-lint/releases/download/v${GOLANGCI_LINT_VERSION}/golangci-lint-${GOLANGCI_LINT_VERSION}-linux-${golangci_arch}.tar.gz" \
        "$tmpdir/golangci-lint.tar.gz"
    tar -xzf "$tmpdir/golangci-lint.tar.gz" -C "$tmpdir"
    install -m 0755 \
        "$tmpdir/golangci-lint-${GOLANGCI_LINT_VERSION}-linux-${golangci_arch}/golangci-lint" \
        "$prefix/bin/golangci-lint"
fi

# actionlint (official release tarball; reads .github/actionlint.yaml).
if [ ! -x "$prefix/bin/actionlint" ] ||
    ! "$prefix/bin/actionlint" -version 2>/dev/null |
    grep -q "^${ACTIONLINT_VERSION}$"; then
    echo "ci-install-tools: installing actionlint $ACTIONLINT_VERSION"
    fetch "https://github.com/rhysd/actionlint/releases/download/v${ACTIONLINT_VERSION}/actionlint_${ACTIONLINT_VERSION}_linux_${actionlint_arch}.tar.gz" \
        "$tmpdir/actionlint.tar.gz"
    tar -xzf "$tmpdir/actionlint.tar.gz" -C "$tmpdir" actionlint
    install -m 0755 "$tmpdir/actionlint" "$prefix/bin/actionlint"
fi

# govulncheck (Go vulnerability scan over the module graph).
if [ ! -x "$prefix/bin/govulncheck" ] ||
    ! go version -m "$prefix/bin/govulncheck" 2>/dev/null |
    grep -q "golang.org/x/vuln[[:space:]]\\+v${GOVULNCHECK_VERSION}"; then
    echo "ci-install-tools: installing govulncheck $GOVULNCHECK_VERSION"
    GOBIN="$prefix/bin" go install \
        "golang.org/x/vuln/cmd/govulncheck@v${GOVULNCHECK_VERSION}"
fi

# spk (the Sandstorm bundle binary) and the package schemas it imports.
include_dir="$prefix/share/tempest-ci/sandstorm-${SANDSTORM_BUNDLE_BUILD}/usr/include"
if [ "$minimal" -eq 0 ]; then
    if [ "$sandstorm_bundle_supported" -eq 0 ]; then
        echo "ci-install-tools: the Sandstorm bundle (schemas, compatibility spk and sandstorm-http-bridge) is x86_64-only; skipping it on $(uname -m). Tempest builds its own spk; set SANDSTORM_INCLUDE and SANDSTORM_HTTP_BRIDGE to arm64 app packaging inputs for make test-app." >&2
    elif [ ! -x "$prefix/bin/spk" ] ||
        [ ! -x "$prefix/bin/sandstorm-http-bridge" ] ||
        [ ! -f "$include_dir/sandstorm/package.capnp" ]; then
        echo "ci-install-tools: installing spk and Sandstorm schemas (bundle $SANDSTORM_BUNDLE_BUILD)"
        bundle="sandstorm-${SANDSTORM_BUNDLE_BUILD}"
        fetch "https://dl.sandstorm.io/${bundle}.tar.xz" "$tmpdir/sandstorm.tar.xz"
        tar -xJf "$tmpdir/sandstorm.tar.xz" -C "$tmpdir" \
            "${bundle}/sandstorm" \
            "${bundle}/bin/sandstorm-http-bridge" \
            "${bundle}/usr/include"
        # spk looks for sandstorm-http-bridge beside its own path, so both
        # binaries are real files in <prefix>/bin (not a symlink).
        install -m 0755 "$tmpdir/${bundle}/sandstorm" "$prefix/bin/spk"
        install -m 0755 "$tmpdir/${bundle}/bin/sandstorm-http-bridge" \
            "$prefix/bin/sandstorm-http-bridge"
        mkdir -p "$prefix/share/tempest-ci/sandstorm-${SANDSTORM_BUNDLE_BUILD}"
        rm -rf "$prefix/share/tempest-ci/sandstorm-${SANDSTORM_BUNDLE_BUILD}/usr"
        cp -R "$tmpdir/${bundle}/usr" \
            "$prefix/share/tempest-ci/sandstorm-${SANDSTORM_BUNDLE_BUILD}/"
    fi
fi

# bpf_asm. The build is slow (a kernel source download), so the workflows
# cache this directory keyed by the kernel release; it is only rebuilt when
# the binary is absent.
bpf_asm="$prefix/ci-bpf/bpf_asm"
if [ ! -x "$bpf_asm" ]; then
    echo "ci-install-tools: building bpf_asm from Linux $LINUX_SOURCE_VERSION"
    fetch "https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-${LINUX_SOURCE_VERSION}.tar.xz" \
        "$tmpdir/linux.tar.xz"
    mkdir -p "$tmpdir/linux"
    tar -xJf "$tmpdir/linux.tar.xz" -C "$tmpdir/linux" --strip-components=1 \
        "linux-${LINUX_SOURCE_VERSION}/tools/bpf" \
        "linux-${LINUX_SOURCE_VERSION}/tools/scripts" \
        "linux-${LINUX_SOURCE_VERSION}/tools/build" \
        "linux-${LINUX_SOURCE_VERSION}/tools/include"
    make -s -C "$tmpdir/linux/tools/bpf" bpf_asm
    install -m 0755 "$tmpdir/linux/tools/bpf/bpf_asm" "$bpf_asm"
fi

path_entries=("$prefix/go/bin" "$prefix/bin" "$prefix/ci-bpf")
if [ -n "${GITHUB_PATH:-}" ]; then
    for dir in "${path_entries[@]}"; do
        printf '%s\n' "$dir" >>"$GITHUB_PATH"
    done
else
    echo "ci-install-tools: add to PATH: $(IFS=:; echo "${path_entries[*]}")"
fi
if [ "$minimal" -eq 0 ]; then
    if [ -n "${GITHUB_ENV:-}" ]; then
        echo "SANDSTORM_INCLUDE=$include_dir" >>"$GITHUB_ENV"
    else
        echo "ci-install-tools: export SANDSTORM_INCLUDE=$include_dir"
    fi
fi
