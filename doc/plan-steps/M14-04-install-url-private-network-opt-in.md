# M14-04 - Document and gate private-network install-by-URL with an opt-in setting

Milestone: M14 - Security audit follow-ups
Plan item: M14.4 (follow-up audit finding 4)
Depends on: M13-07
Blocks: nothing
Size: one day
Status: implemented

## Context

Follow-up security audit of the M13 hardening fixes at commit `53d983d`
(2026-12-22). `M13-07` moved install-by-URL onto the shared network policy.
`internal/server/main/install_fetch.go:25-31` defines a package-level
`installURLPolicy` with `settings: nil`, so `networkPolicy.allowPrivate()`
(`internal/server/main/ipnet.go:99-107`) always returns false for that policy;
`defaultInstallURLTransport` (`install_fetch.go:38-46`) caches a transport
around it behind a `sync.Once`, and `fetchInstallPackage`
(`internal/server/main/market.go:495-499`) uses it when the package test seam
`installURLTransport` is nil. `networkPolicy.checkAddr`
(`ipnet.go:128-155`) always refuses loopback, link-local, multicast,
unspecified, limited broadcast and the server's own addresses; private
(RFC 1918 / IPv6 unique-local) addresses are refused unless `allowPrivate` is
true.

This is intentional SSRF hardening, but it is an operator-visible behavior
change with no escape hatch: an operator who hosts `.spk` files on an
internal HTTPS mirror or LAN host (the common self-hosted/air-gapped case)
can no longer use install-by-URL — only manual upload works. `M13-07` also
deliberately refused to reuse `ALLOW_PRIVATE_NETWORK` because install-by-URL
is a platform action, not an app network capability. The existing docs only
say the policy ignores `ALLOW_PRIVATE_NETWORK`
(`doc/hardening.md:84-87`); `doc/configure.md:60` documents
`ALLOW_PRIVATE_NETWORK` for apps only.

Settings plumbing facts:

- Admin settings are declared in `capnp/settings.capnp` as entries in the
  `adminSettings` `List(Setting)` (see `ALLOW_PRIVATE_NETWORK` at
  `capnp/settings.capnp:152-160`); `internal/server/settings/settings.go`
  builds `settingsInfo` from the generated schema. Generated `*.capnp.go`
  files are gitignored and produced by `make build`/`capnp compile`.
- `server.settings` (`internal/server/main/server.go:67-92`) is the layered
  env > database > schema-default source with `GetBool`; handlers reading it
  see live changes without restart.
- `scripts/doc-check.sh` fails if a `capnp/settings.capnp` setting name is
  missing from `doc/configure.md`. The installed `tempest.conf` example is
  generated from `env.sh.example`, which should carry the commented/exported
  default.

Line numbers are as of commit `53d983d`.

## Goal

There is a documented, default-off admin setting
`INSTALL_URL_ALLOW_PRIVATE_NETWORK`. When off (the default), install-by-URL
still refuses private addresses and `ALLOW_PRIVATE_NETWORK` has no effect on
it. When an admin turns it on, install-by-URL may reach RFC 1918 / IPv6
unique-local addresses (an internal mirror), while loopback, link-local
(including metadata endpoints), multicast, unspecified, limited broadcast,
the server's own addresses and invalid literals remain refused. The setting
is read live like other admin settings.

## Requirements

R1. Add a setting to `capnp/settings.capnp` `adminSettings` (append or place
   next to `ALLOW_PRIVATE_NETWORK`):

   - name: `INSTALL_URL_ALLOW_PRIVATE_NETWORK`
   - type: `bool`, default `false`
   - comment: let the admin opt install-by-URL into RFC 1918 / IPv6
     unique-local hosts (for an internal package mirror); loopback,
     link-local, multicast, unspecified, limited broadcast and the server's
     own addresses are always refused; this does not affect app network
     capabilities and `ALLOW_PRIVATE_NETWORK` is still not honoured for
     install-by-URL.

   Regenerate the generated schema with the project build (do not commit
   `*.capnp.go`). Add a default-false assertion in
   `internal/server/settings/settings_test.go` `TestGetBool` beside the
   `ALLOW_PRIVATE_NETWORK` check.

R2. Give `networkPolicy` a configurable private-address setting key:

   - add an optional field (for example `privateSetting string`) to
     `networkPolicy` in `ipnet.go`;
   - `allowPrivate()` reads that key when non-empty, otherwise
     `"ALLOW_PRIVATE_NETWORK"`; a nil settings source stays closed (false);
   - make the refusal message in `checkAddr` name the setting that would
     allow the address (the policy's key) instead of always saying
     `ALLOW_PRIVATE_NETWORK`, so an install-by-URL refusal does not instruct
     the admin to set the app-only setting. Keep wrapping `errAddressDenied`
     and the message's explanation of private addresses.

   Existing policies (`newNetworkPolicy(s.settings)`) behave exactly as
   before.

R3. Wire the server's live settings and the new setting into install-by-URL:

   - replace the package-level `installURLPolicy` / `installURLDefaultOnce` /
     `installURLDefaultTransport` caching in `install_fetch.go` with a
     per-server policy and cached transport. For example add to `server` in
     `server.go`:
     `installURLHTTPOnce sync.Once` and `installURLHTTP *http.Transport`
     (do not collide with the existing package-level test seam variable
     `installURLTransport` in `market.go`);
   - add a method returning the server's install policy:
     `networkPolicy{settings: s.settings, privateSetting: "INSTALL_URL_ALLOW_PRIVATE_NETWORK", resolver: net.DefaultResolver, selfAddrs: localAddresses()}`
     and a method that lazily builds `newInstallURLTransport(policy)` once
     per server;
   - in `fetchInstallPackage`, keep the `installURLTransport` test-seam
     override (non-nil wins, unchanged behavior for existing httptest tests)
     and otherwise use the server's cached policy transport; pass a pointer to
     the server's policy into `installRedirectCheck` (or build it locally and
     pass `&policy`), so the redirect check uses the same live setting;
   - because `allowPrivate()` reads `p.settings.GetBool(...)` on each check,
     toggling the setting applies to the next resolution/connection without a
     restart. Do not rebuild a transport per request.

R4. Tests (`internal/server/main/install_fetch_test.go`, `ipnet_test.go`):

   - policy with a fake settings source
     (`INSTALL_URL_ALLOW_PRIVATE_NETWORK=true`, `privateSetting` set) allows
     an RFC 1918 / ULA answer (10.x, 192.168, fd00::) through resolve/dial
     using the existing fake resolver/recording dialer helpers, while the
     same policy with the setting absent/false refuses it with
     `errAddressDenied`;
   - with the setting true, loopback (127.0.0.1, ::1, ::ffff:127.0.0.1),
     link-local (169.254.169.254, fe80::1), multicast, unspecified and the
     server's own address are still refused and no dial occurs;
   - `ALLOW_PRIVATE_NETWORK=true` alone does not enable private install URLs
     (the install policy reads only the new setting);
   - changing the fake settings map from false to true changes the verdict on
     the next `Check`/dial without rebuilding the policy/transport;
   - the server's install policy method uses the new setting key and
     `s.settings`; existing `TestInstallURLFetchRejectsLoopback`,
     `TestInstallURLTransportRejectsDeniedAddress`,
     `TestInstallURLTransportUsesCheckedAddress` and
     `TestInstallURLRejectsRedirectToPrivateHost` keep passing.

R5. Documentation and examples:

   - add a row to the settings table in `doc/configure.md` (next to
     `ALLOW_PRIVATE_NETWORK`) describing
     `INSTALL_URL_ALLOW_PRIVATE_NETWORK` (`bool`, default `false`), what it
     opens (RFC 1918 / ULA only), what stays refused, default-off rationale,
     and that it is read live;
   - add a commented/exported default to `env.sh.example` beside
     `ALLOW_PRIVATE_NETWORK` (`export INSTALL_URL_ALLOW_PRIVATE_NETWORK=false`
     with a short comment that it is for an internal package mirror and
     loopback/link-local/self stay refused);
   - update the SSRF bullet in `doc/hardening.md:84-87` to say install-by-URL
     keeps `ALLOW_PRIVATE_NETWORK` ignored and has its own default-off
     `INSTALL_URL_ALLOW_PRIVATE_NETWORK` opt-in for RFC 1918/ULA; loopback,
     link-local, multicast and self addresses remain always refused.

## Design

`ipnet.go`:

```go
type networkPolicy struct {
    settings       settings.Source
    privateSetting string // empty means "ALLOW_PRIVATE_NETWORK"
    resolver       addrResolver
    selfAddrs      []netip.Addr
}

func (p networkPolicy) privateSettingName() string {
    if p.privateSetting != "" {
        return p.privateSetting
    }
    return "ALLOW_PRIVATE_NETWORK"
}

func (p networkPolicy) allowPrivate() bool {
    if p.settings == nil {
        return false
    }
    return p.settings.GetBool(p.privateSettingName())
}
```

`install_fetch.go` / `server.go`:

```go
const installURLAllowPrivateSetting = "INSTALL_URL_ALLOW_PRIVATE_NETWORK"

func (s *server) installURLPolicy() networkPolicy {
    return networkPolicy{
        settings:       s.settings,
        privateSetting: installURLAllowPrivateSetting,
        resolver:       net.DefaultResolver,
        selfAddrs:      localAddresses(),
    }
}

func (s *server) defaultInstallURLTransport() *http.Transport {
    s.installURLHTTPOnce.Do(func() {
        policy := s.installURLPolicy()
        s.installURLHTTP = newInstallURLTransport(policy)
    })
    return s.installURLHTTP
}
```

The policy's `selfAddrs` can be snapshotted once per server; `settings` is
the live source. `CheckRedirect` receives `&policy` (use the same policy the
transport was built with so the live setting is shared).

## Steps

1. Add the setting to `capnp/settings.capnp`; regenerate with `make build`.
2. Add `privateSetting`/`privateSettingName` to `networkPolicy`, use it in
   `allowPrivate` and in the refusal message; keep existing behavior.
3. Move the install policy/transport from package globals to per-server
   state; keep the `installURLTransport` test seam; update
   `fetchInstallPackage` and redirect check.
4. Add/adjust policy, dial and server-wiring tests.
5. Update `doc/configure.md`, `env.sh.example`, `doc/hardening.md`, and the
   settings default test.
6. Run `make build`, focused Go tests, settings tests, `doc-check.sh`,
   `make check`.

## Tests

- New policy tests: `TestAllowPrivateWhenConfigured`-style install-policy
  variant covering private allowed when the new setting is true, refused
  when false/absent, loopback/link-local/multicast/unspecified/self always
  refused, live toggle, and `ALLOW_PRIVATE_NETWORK` having no effect on the
  install policy.
- `TestInstallURLFetchRejectsLoopback` and the existing
  `install_fetch_test.go` transport/redirect tests keep passing.
- `TestGetBool` asserts `INSTALL_URL_ALLOW_PRIVATE_NETWORK` defaults to false.
- `scripts/doc-check.sh` passes with the new `doc/configure.md` row.

## Legacy import parity

No database schema or column change; adding a capnp admin setting changes
generated config schema only, not SQLite tables. Importer and `M7-05a` parity
table untouched.

## Definition of done

- `gofmt -l internal/server/main/install_fetch.go internal/server/main/ipnet.go internal/server/main/server.go internal/server/main/market.go internal/server/main/*_test.go internal/server/settings/settings_test.go`
  reports nothing.
- `make build` succeeds and regenerates capnp Go files (do not commit them).
- `go test ./internal/server/settings -count=1` passes.
- `go test ./internal/server/main -run 'InstallURL|AllowPrivate|NetworkPolicy' -count=1`
  passes and `go test ./internal/server/main -count=1` passes.
- `./scripts/doc-check.sh` and `make check` pass.

## Pitfalls

- Do not pass `s.settings` and leave the key as `ALLOW_PRIVATE_NETWORK`: the
  whole point is a separate default-off setting; `M13-07` explicitly
  established that `ALLOW_PRIVATE_NETWORK` must not open the platform fetcher.
- Do not move `checkAddr`'s private case before the loopback/link-local/
  multicast cases or relax `IsPrivate`: the new setting may only open RFC
  1918/ULA, never loopback, metadata/link-local, multicast, unspecified,
  broadcast or the server's own addresses.
- Keep a nil `settings` source closed (`allowPrivate()` false) so bare
  `&server{}` fixtures and the default policy stay safe.
- `installURLTransport` is a package-level test seam used by many
  `market_test.go` tests; do not rename or remove it. Choose different names
  for the server's cached transport fields (and guard `s == nil` only if a
  test builds a bare server and calls fetchInstallPackage; prefer passing
  through `s.defaultInstallURLTransport()` when `s.settings` is set).
- The generated `capnp/settings*.go` files are gitignored; after editing the
  schema run the build before running Go tests or `go generate` paths that
  depend on `settingsInfo`.
- `doc-check.sh` requires every schema setting in `doc/configure.md`; missing
  the row fails the gate. `tempest.conf.example` comes from `env.sh.example`,
  so keep the commented/exported default there too.
- Turning the setting off does not close already-idle pooled connections to a
  previously allowed private host; note this admin caveat in the
  Implementation notes (next request to that host reuses the idle connection
  until the transport's IdleConnTimeout expires). Do not build a transport per
  request to work around it.
- Do not import `net` into `server.go` unnecessarily if the policy builder
  lives in `install_fetch.go`; keep the server-scoped helper in
  `install_fetch.go` and only add fields to `server`.

## Implementation notes

Implemented as specified. `networkPolicy.privateSetting` (empty means
`ALLOW_PRIVATE_NETWORK`) is used by `privateSettingName()`, `allowPrivate()`
and the private-address refusal message. `install_fetch.go` now has
`installURLAllowPrivateSetting`, `(*server).installURLPolicy()` and
`(*server).defaultInstallURLTransport()`, cached through
`server.installURLHTTPOnce`/`server.installURLHTTP`; `fetchInstallPackage`
keeps the package-level `installURLTransport` test seam and otherwise passes a
server policy to both the transport and `installRedirectCheck`. The
`capnp/settings.capnp` entry is appended after `ALLOW_PRIVATE_NETWORK`; the
generated Go file is gitignored and regenerated by `make build`.

Tests added: `TestInstallURLPolicyPrivateNetworkOptIn` (ipnet_test.go;
private RFC 1918/ULA allowed when the install setting is true, refused with
`errAddressDenied` and the install setting named when false/absent,
`ALLOW_PRIVATE_NETWORK` alone ineffective, loopback/link-local/multicast/
unspecified/broadcast/self always refused with no dial, live toggle on the
same policy and dialer) and `TestServerInstallURLPolicyUsesOwnSetting`
(install_fetch_test.go; server policy uses the install key and live settings,
transport cached per server). `TestGetBool` asserts the default false.
RED proven by making `privateSettingName()` return `ALLOW_PRIVATE_NETWORK`.
`doc/configure.md`, `doc/hardening.md` and `env.sh.example` updated.
`gofmt -l`, `make build`, settings/main focused tests, `doc-check.sh` and the
full `internal/server/main` package passed.

Admin caveat: turning `INSTALL_URL_ALLOW_PRIVATE_NETWORK` off does not close
already-idle pooled connections to a previously allowed private host; a
request to that host may reuse the idle connection until the transport's
`IdleConnTimeout` (30 s) expires. New resolutions/connections are checked
against the live setting.
