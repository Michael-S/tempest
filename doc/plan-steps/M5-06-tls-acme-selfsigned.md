# M5-06 - TLS: wire ACME, add self-signed generation

Milestone: M5 - Deployment and operations
Plan item: M5.6
Depends on: M5-01 (GetCertificate), M3-07a (settings store)
Blocks: M5-08
Size: 3-4 days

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
