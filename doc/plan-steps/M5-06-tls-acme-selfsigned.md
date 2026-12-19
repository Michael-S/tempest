# M5-06 - TLS: wire ACME, add self-signed generation

Milestone: M5 - Deployment and operations
Plan item: M5.6
Depends on: M5-01 (GetCertificate), M3-07a (settings store)
Blocks: M5-08
Size: 3-4 days
Status: implemented

## Context

`internal/server/acme/acme.go` is complete enough to obtain a certificate via
DNS-01 (`ConfigFromSettings`, `ToLego`, `ToClient`, DNS provider lookup) but is
**never called** - grep shows no importer outside the package.

Two bugs block wiring it:

1. There is no certificate store, no renewal loop, and `main.go` only uses
   `HTTPS_CERT_FILE`/`HTTPS_KEY_FILE`.

(The schema typo that made `acme.go` and `capnp/settings.capnp` disagree on
`ACME_DNS_PROVIDER`/`ACME_DNS_PROIVDER` was fixed in `M3-07a` by renaming the
schema field; there is no alias to maintain.)

Wildcard certificates are mandatory here: grain UIs are served from
`ui-<grainID>.<root>`, which DNS-01 covers (`*.example.com` + `example.com`)
and HTTP-01 cannot.

## Goal

Setting `ACME_EMAIL`, `ACME_DIRECTORY_URL` and a DNS provider makes Tempest
obtain and renew a wildcard certificate automatically, serve it, and survive
restarts. With no certificate configured, `tempest cert self-signed` generates
one for testing.

## Requirements

R1. Certificate store: `<localstatedir>/sandstorm/certs/<root>/` containing
   `cert.pem`, `key.pem` (0600), and `meta.json` (domains, notAfter, issuer).
R2. ACME flow (at startup and every 12h):
   - if a valid cert with >30 days remaining exists, load it
   - else obtain a new one for `[root, "*."+root]` via DNS-01
   - write atomically (temp + rename), then reload the TLS config
   - persist the ACME account key at `<localstatedir>/sandstorm/acme/account.key`
     (lego needs a stable account or you hit rate limits)
R3. `tls.Config.GetCertificate` returns the current cert from an atomic pointer;
   reload needs no restart (`M5-01` R6).
R4. Settings: `ACME_EMAIL`, `ACME_DIRECTORY_URL` (default
   `https://acme-v02.api.letsencrypt.org/directory`), `ACME_DNS_PROVIDER`,
   plus the provider's own env vars (lego reads them directly - document that
   they must be in the process environment, not the DB).
R5. Failure handling: if ACME fails and a valid cert exists, keep serving it and
   log an error; if none exists, fall back to HTTP-only and log loudly. Never
   crash the server because Let's Encrypt is down.
R6. `tempest cert self-signed [--hosts root,*.root]`: generates a 90-day
   self-signed cert (ECDSA P-256) into the store, prints the fingerprint, and
   warns that browsers will not trust it.
R7. `tempest cert show` prints subject, SANs, expiry, issuer.
R8. Rate limits: do not attempt more than 5 ACME orders per day (persist the
   attempt count). Let's Encrypt's limits are per registered domain and
   failures are expensive.

## Design

```go
type certManager struct {
    mu    sync.Mutex
    cur   atomic.Pointer[tls.Certificate]
    store string
    cfg   acme.Config
}
func (m *certManager) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error)
func (m *certManager) Ensure(ctx context.Context) error
```

## Steps

1. `internal/server/acme`: add account key persistence, expose
   `Obtain(ctx, domains) (certPEM, keyPEM, error)`.
2. `internal/server/tls/certmanager.go` (new): store, atomic pointer, renewal
   loop.
3. `main.go`: construct the manager when ACME is configured; use it in
   `TLSConfig.GetCertificate`.
4. `cmd/tempest`: `cert` subcommands.
5. `make build`.

## Tests

- `TestCertStoreRoundTrip`.
- `TestRenewalSkippedWhenValid`: 60-day cert -> no ACME call.
- `TestRenewalTriggeredWhenExpiring`: 10-day cert -> obtain called.
- `TestACMEFailureKeepsOldCert`.
- `TestSelfSignedGenerated`: SANs, key mode 0600, expiry ~90d.
- `TestRateLimitPersisted`.
- `TestGetCertificateReturnsCurrent` (hot reload).

ACME itself must be tested against a fake directory server (pebble) or mocked
via an interface; do not hit Let's Encrypt in tests.

## Definition of done

- `./scripts/run-tests.sh` passes; `make build` passes.
- Manual: `tempest cert self-signed`, start with `HTTPS_CERT_FILE` unset and
  ACME disabled, confirm HTTPS works with the self-signed cert and grain
  subdomains load after accepting the warning.

## Pitfalls

- Wildcard certs **require** DNS-01; there is no HTTP-01 path for
  `ui-*.<root>`. Say this in the docs; users will otherwise try HTTP-01 and
  fail at the first grain.
- lego's DNS providers read credentials from the environment at construction
  time (`acme.go:26-31` even has a comment about it). If settings live in the
  DB (`M3-07`), the provider will not see them - either document env-only for
  provider credentials or set them into the process env before constructing.
- The ACME account key must survive reinstall and backup. `M5-04`'s archive
  does **not** include `acme/` today (it covers the database, `apps/`,
  `grains/`, the session key and the env file), so this step must add the
  directory to `internal/server/backup`'s `Backup` (one more tree beside `apps/`)
  and to `restore`'s tests.
- Renewal must not block startup: do the first `Ensure` in a goroutine and serve
  the existing cert (or HTTP) until it completes.
- Do not log the private key or the account key; `meta.json` must not contain
  secrets.

## Implementation notes

Implemented on `main` in the M5-06 commit, with the plan-doc updates in a
separate "Docs: sync plan steps with M5-06" commit.

What shipped:

- `internal/server/acme`: `Config.AccountKeyPath`/`RegistrationPath` and
  `Obtain(ctx, domains)` (certificate chain and key in PEM, DNS-01 only).
  `acme/account.key` (0600) and `acme/account.json` persist the ACME account;
  `ACME_DIRECTORY_URL` gained the Let's Encrypt production default in
  `capnp/settings.capnp`, whose `ACME_DNS_PROVIDER` comment and
  `env.sh.example` document that lego reads the provider's own credentials
  from the process environment, not the database. lego v4 has no
  context-aware API, so `Obtain` attaches `ctx` to its HTTP transport.
- `internal/server/tls` (new): `certstore.go` (`StoreDir`, `WriteCert` with
  atomic key->cert->meta renames, `Load`, `LoadCertificate`),
  `selfsigned.go` (`GenerateSelfSigned`, ECDSA P-256, 90 days),
  and `certmanager.go` (`Manager`: atomic `*tls.Certificate` pointer,
  `GetCertificate`, `TLSConfig`, `Ensure`, `Run`; 30-day `RenewBefore`,
  12h `RenewInterval`; 5 orders per 24h persisted in `acme/attempts.json`
  before contacting ACME; failure keeps the current certificate).
- `internal/server/main/certs.go`: `configureTLS` and `setupCertificates`.
  An explicit `HTTPS_CERT_FILE`/`HTTPS_KEY_FILE` pair wins; otherwise a
  stored cert or ACME enables HTTPS through the manager. ACME is enabled
  when `ACME_DNS_PROVIDER` is set and lego can construct the provider (an
  empty `ACME_EMAIL` only warns); an invalid provider logs an error and
  disables ACME without stopping startup (R5). `HTTPConfig.TLS` tells
  `listenerSpecs` to bind the TLS port when the manager serves it. `main`
  starts `go certMgr.Run(ctx)` after `ctx` exists, so the first `Ensure`
  is off the startup path.
- `cmd/tempest/cert.go`: `cert self-signed [--hosts H1,H2]
  [--sandstorm-dir DIR]` (default hosts `root,*.root` from `BASE_URL`) and
  `cert show [--sandstorm-dir DIR]`. Settings come from env > database (if
  one exists) > schema default, matching the server.
- `internal/server/backup`: `acme/` and `certs/` are archived when present;
  the archive-layout and restore-round-trip tests cover both.

Deviations and decisions:

1. The Pitfall asked for `acme/` in backups; the user chose to include both
   `acme/` and `certs/`, so a restored server also keeps its certificates.
2. The store directory is the `BASE_URL` host with any port stripped (a
   port cannot be a SAN); R1's `<root>` is that host. `cert self-signed`
   and `cert show` accept `--sandstorm-dir` (default
   `<localstatedir>/sandstorm`) so they can be tested and pointed at
   another install.
3. First boot with ACME enabled and no certificate binds HTTPS immediately
   and refuses handshakes until the async `Obtain` completes (user
   decision); plain HTTP keeps serving. No restart is needed after
   issuance.
4. The Design sketch's `certManager` became `tls.Manager`, and the renewal
   loop is `Run` (started as a goroutine) rather than part of `Ensure`.
5. Self-signed certificates are a local CA (`CA:TRUE`, `KeyUsageCertSign`, 10
   years, stored as `ca.pem`/`ca-key.pem`) plus a separate ECDSA P-256 leaf
   (`CA:FALSE`, EKU serverAuth, 90 days) signed by it; the key is still ECDSA
   P-256. The original single `CA:TRUE` cert failed in Firefox
   (`MOZILLA_PKIX_ERROR_CA_CERT_USED_AS_END_ENTITY`), which rejects a CA
   certificate used as an end-entity. Re-running `tempest cert self-signed`
   reuses a valid stored CA so clients keep trusting it.
6. No database table or column changed (the `settings.capnp` edit is a
   setting default only), so there is no legacy importer mapping.

Tests added: the seven named in this step, plus `TestAccountKeyPersisted`,
`TestRegistrationRoundTrip` and `TestLoadRegistrationMissingFile` in
`internal/server/acme`; `TestConfigureTLSStoredSelfSignedCert` (the
automated form of the manual DoD), `TestConfigureTLSNoCertificateOrACME`,
`TestConfigureTLSExplicitCertFilesWin`,
`TestConfigureTLSInvalidACMEProviderIsNotFatal` and
`TestRootHostnameStripsPort` in `internal/server/main`; and
`TestCertSelfSignedAndShow`, `TestCertSelfSignedHostsFlag`,
`TestCertShowMissingStore`, `TestCertUnknownSubcommand` in `cmd/tempest`.
`TestBackupArchiveLayout` and `TestRestoreRoundTrip` were extended for
`acme/` and `certs/`. RED was proven by mutating the renewal threshold
(skipped-renewal test fails), the persistent rate-limit guard
(`TestRateLimitPersisted` fails) and the atomic store (hot-reload test
fails).

Verification: `./scripts/run-tests.sh -count=1` and `make build` pass. The
manual DoD (start the server with `HTTPS_CERT_FILE` unset and ACME
disabled, accept the self-signed warning, load a grain subdomain) was not
run on this host because it needs an installed layout/privileged launch;
its automated equivalent is `TestConfigureTLSStoredSelfSignedCert` plus
the existing `TestServeTLS`, and the built binary was smoke-tested for
`cert self-signed` and `cert show` (store layout, 0600 key, fingerprint).
