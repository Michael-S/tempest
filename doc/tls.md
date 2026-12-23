# TLS and DNS

Grain UIs are served from `ui-<grainID>.<BASE_URL host>`, so the certificate
must cover both the root host and its wildcard (`root` and `*.root`). Wildcard
certificates require **DNS-01**; HTTP-01 cannot issue a wildcard, and a
certificate for only the root host makes every grain load with a TLS error.

## DNS records

Create DNS records for the root host and a wildcard, pointing at the server:

```dns
tempest.example.com.    A    203.0.113.10
*.tempest.example.com.  A    203.0.113.10
```

Use `AAAA` if you serve IPv6. `BASE_URL` must be a DNS name, not an IP literal:
the root routes can be tested with an IP literal but `ui-<id>.<host>` cannot.
With a reverse proxy, these names point at the proxy.

The DNS-01 challenge itself also needs the provider's API credentials; see
below.

## Automatic certificates with ACME (DNS-01)

Set these in `/opt/tempest/tempest.conf` and restart:

```sh
BASE_URL=https://tempest.example.com
ACME_EMAIL=admin@example.com
ACME_DNS_PROVIDER=cloudflare
# Provider credentials, read by lego from the process environment:
# CF_API_TOKEN=...
```

`ACME_DNS_PROVIDER` is a
[lego DNS provider](https://go-acme.github.io/lego/dns/) name. The three ACME
settings are restart-required. `ACME_DIRECTORY_URL` defaults to Let's Encrypt
production (`https://acme-v02.api.letsencrypt.org/directory`); use the staging
directory while testing to avoid rate limits:

```sh
ACME_DIRECTORY_URL=https://acme-staging-v02.api.letsencrypt.org/directory
```

**Provider credentials are environment-only.** lego reads its provider's
credentials (for example `AWS_ACCESS_KEY_ID` for Route 53, or a provider-specific
token) from the `tempest` process environment. Put them in `/opt/tempest/tempest.conf`;
putting them in `/admin/settings` or the database does not work.

With ACME configured:

- The first Ensure runs asynchronously at startup. On first boot with no
  certificate, the HTTPS listener binds immediately and refuses handshakes
  until issuance completes; plain HTTP keeps serving. No restart is needed once
  the certificate is written.
- The certificate and account are stored under
  `<localstatedir>/sandstorm/certs/<root>/` and
  `<localstatedir>/sandstorm/acme/` (see the store layout below).
- Renewal runs every 12 hours and renews when fewer than 30 days remain. On a
  failed renewal the existing valid certificate stays in place and the error is
  logged.
- At most 5 ACME orders per 24 hours are attempted; the count is persisted in
  `acme/attempts.json`.
- An invalid provider name or missing provider credentials log an error and
  disable ACME rather than stopping the server.

Offline mode (`OFFLINE_MODE=true`) disables ACME unless `ACME_DIRECTORY_URL`
points at a local directory (`localhost`, `.local`, loopback or RFC 1918); see
[Offline](offline.md).

## Explicit certificate files

Set both `HTTPS_CERT_FILE` and `HTTPS_KEY_FILE` in `/opt/tempest/tempest.conf` to use a
certificate you manage yourself (for example from `certbot` with a DNS-01 hook
or your own CA). The key file must be readable only by its owner: Tempest
refuses to start when group or other permission bits are set. An explicit pair
takes precedence over a stored or ACME certificate.

## Certificate store

Automatic and self-signed certificates live under
`<localstatedir>/sandstorm/certs/<root>/`, where `<root>` is the `BASE_URL`
host with any port removed:

- `cert.pem` — certificate chain (for `tempest cert self-signed`, the leaf
  followed by the local CA)
- `key.pem` — private key, mode 0600
- `meta.json` — domains, expiry, issuer (no secrets)
- `ca.pem` — local CA certificate, written by `tempest cert self-signed`; this
  is the file clients import into their trust store
- `ca-key.pem` — local CA private key, mode 0600, kept so a re-run of
  `tempest cert self-signed` issues a new leaf under the same trusted CA

The ACME account is persisted outside the store under
`<localstatedir>/sandstorm/acme/`:

- `account.key` — ACME account key, mode 0600
- `account.json` — ACME account registration
- `attempts.json` — persisted order attempts for the daily limit

Whole-server backups include both `certs/` and `acme/` (see [Backup](backup.md)).

## Self-signed certificates

For testing, generate a local CA and a 90-day ECDSA P-256 server certificate
for the root host and its wildcard:

```sh
sudo -u sandstorm env BASE_URL=https://tempest.example.com /opt/tempest/bin/tempest cert self-signed
```

The command creates a local root CA (`ca.pem` / `ca-key.pem`, 10 years) and a
separate end-entity leaf certificate (`cert.pem` holds leaf + CA, `key.pem` is
the leaf key) signed by it. The split is required, not just tidier: browsers
treat a certificate with basic constraints `CA:TRUE` as a CA and refuse to use
it as a TLS server certificate. Firefox rejects it outright with
`MOZILLA_PKIX_ERROR_CA_CERT_USED_AS_END_ENTITY`, and it cannot be clicked
through; a `CA:FALSE` self-signed cert cannot be imported as a trust anchor
either. Trust the CA, serve the leaf.

Pass `--hosts host1,host2` to override the SAN list, and `--sandstorm-dir DIR`
to target a non-default data directory:

```sh
sudo -u sandstorm env BASE_URL=https://tempest.example.com /opt/tempest/bin/tempest cert self-signed --hosts tempest.example.com,*.tempest.example.com
```

`tempest cert` reads `BASE_URL` from its process environment and the database
(if one exists); it does not read `/opt/tempest/tempest.conf`, hence the inline `env`.
The store directory is derived from the `BASE_URL` host, so set it even when
passing `--hosts`.

Re-running the command reuses `ca.pem`/`ca-key.pem` while the CA has more than
90 days left, issuing a new leaf under the same CA. Clients that already trust
`ca.pem` need no further import; a fresh CA is only created when the CA is
missing, malformed, or close to expiry.

Trust the CA (not `cert.pem`) on the clients that will connect to Tempest:

- **Firefox:** Settings → Privacy & Security → Certificates → View
  Certificates… → Authorities → Import…, select
  `<localstatedir>/sandstorm/certs/<root>/ca.pem`, tick "Trust this CA to
  identify websites", then restart Firefox. Importing the leaf or an
  "Add Exception" on the warning page only covers one exact host; grains and
  published sites are served on subdomains (`ui-<grainID>.<root>`,
  `<publicId>.<root>`), so trust the wildcard-bearing CA instead.
- **Chrome/Chromium on Linux:** `certutil -A -n "Tempest Local CA" -t "C,," -i
  ca.pem -d sql:$HOME/.pki/nssdb` (the browser's NSS database), or install
  `ca.pem` in the system trust store if the browser reads it.
- **curl and other OpenSSL tools:** pass `--cacert
  <localstatedir>/sandstorm/certs/<root>/ca.pem`, or install it as
  `/usr/local/share/ca-certificates/tempest-local-ca.crt` and run
  `sudo update-ca-certificates`.

Inspect the stored certificate:

```sh
sudo -u sandstorm env BASE_URL=https://tempest.example.com /opt/tempest/bin/tempest cert show
```

It prints subject, SANs, expiry, issuer, and fingerprint of the served leaf;
the issuer is the local CA (`Tempest Local CA (<root>)`). The directory is mode
0700 owned by the service user, so copy `ca.pem` out as that user (or read it
with `sudo -u sandstorm`) before importing it into a desktop browser.

## Reverse proxy

When a reverse proxy terminates TLS and forwards HTTP to Tempest:

1. Point `BASE_URL` at the public HTTPS URL (or an equivalent public URL). If
   the proxy exposes a different URL/port than `BASE_URL`, set
   `OAUTH_REDIRECT_BASE` to the external base URL used for OAuth callbacks.
2. Set `HTTP_PORT` to the port Tempest should listen on locally (for example
   `8080`), and leave `HTTPS_CERT_FILE`/`HTTPS_KEY_FILE`/ACME unset if the proxy
   owns TLS.
3. Set `TRUST_PROXY=true`. This is **required**: without it Tempest ignores
   `X-Forwarded-Proto` and `X-Forwarded-Host`, so host validation sees the
   proxy's `Host` (often not the root domain and answered with 403), cookies do
   not get the `Secure` flag correctly, redirects can point at the wrong scheme
   or host, and OAuth/Origin checks compare the wrong values. Enable it only
   when the proxy is the sole route to Tempest; if the HTTP port is directly
   reachable, clients can spoof those headers.
4. Have the proxy preserve `Host` (or send `X-Forwarded-Host` /
   `X-Forwarded-Proto`) and support WebSocket upgrades on `/_capnp-api`, plus
   request/response streaming for grain traffic. Do not strip `Origin`; the
   server rejects a foreign `Origin` on the capability API and validates the
   `Host` on every route.
5. Forward both `*.example.com` and `example.com` to the same backend and pass
   the original hostname through, so `ui-<grainID>.<host>` routes reach the
   grain handler.

## HTTP/3 and QUIC

Tempest can serve HTTP/3 (QUIC) alongside HTTPS on the same addresses and
numeric port as `HTTPS_PORT`. It is opt-in and off by default:

```sh
HTTP3_ENABLED=true
```

Set it in `/opt/tempest/tempest.conf` and restart (`HTTP3_ENABLED` is
restart-required). It requires an HTTPS listener (a certificate pair, a stored
certificate, or ACME); without one Tempest logs
`HTTP3_ENABLED requires HTTPS; not binding UDP listeners` and binds no UDP
listener.

Open the TLS port on **UDP** as well as TCP. For example, with the default
`HTTPS_PORT=443`:

```sh
sudo ufw allow 443/udp
```

With nftables, allow `udp dport 443 accept`; in a cloud security group, add an
inbound rule for UDP port 443. Substitute `HTTPS_PORT` if it is not 443. The
UDP port is a separate public port from the TCP HTTPS port; forwarding only TCP
leaves HTTP/3 unreachable.

Clients discover HTTP/3 through the `Alt-Svc: h3=":<HTTPS_PORT>"; ma=86400`
response header on direct TLS responses. A client that cannot reach the UDP
port falls back to HTTP/2 over TCP automatically. Browsers cache `Alt-Svc`, so
a browser that already loaded the site over HTTP/2 may keep using HTTP/2 until
the cached entry expires; verify HTTP/3 with a fresh browser profile or the
developer tools protocol column (`h3`).

Over HTTP/3 the shell, grain UIs, static assets and the `/shell/api/events` SSE
stream work as they do over HTTPS/HTTP/2. Two limitations:

- The `/_capnp-api` Cap'n Proto WebSocket stays on TCP HTTP/1.1 or HTTP/2
  (browsers open WebSocket connections over TCP automatically). A direct HTTP/3
  request to `/_capnp-api` is rejected with a 400 explaining this.
- WebTransport is not implemented.

Request-body read deadlines are enforced over HTTP/3 too: the 60 s body bound
and the longer restore and package-upload overrides apply because the pinned
quic-go implements stream read deadlines.

Behind a TLS-terminating reverse proxy, Tempest does not advertise `Alt-Svc`
(it only advertises on a direct TLS connection, not on an `X-Forwarded-Proto`
header), and the proxy owns HTTP/3 termination and discovery; see
[Reverse proxy](#reverse-proxy). With a direct HTTPS listener, certificate
rotation (ACME renewal or `tempest cert self-signed`) applies to HTTP/3
connections without restarting the server.