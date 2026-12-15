# Configure

Tempest reads system-wide settings from three layers, highest precedence first:

1. the process environment (under systemd, the keys in `/etc/tempest/env`);
2. the `settings` table in the database, written by the admin settings page at
   `/admin/settings`;
3. the schema default in `capnp/settings.capnp`.

The admin page shows each setting's effective value, type, default, and source
(`env`, `db`, or `default`). Because the environment wins, editing a setting in
the admin page appears to do nothing when the same name is set in
`/etc/tempest/env`.

Secret settings are write-only in the admin page: their displayed value is
`<set>` or empty, and log output redacts values whose names end in `_SECRET`,
`_PASSWORD`, or `_KEY`.

## Changing settings

- **Environment:** edit `/etc/tempest/env`, then restart with
  `sudo tempest restart`. The file is read only by the systemd unit
  (`EnvironmentFile=-/etc/tempest/env`); it is optional.
- **Database:** use `/admin/settings`. Changes to live-editable settings apply
  on the next request or check. The server **rejects** a change to a
  restart-required setting in this page (HTTP 400). To change a
  restart-required setting, set it in `/etc/tempest/env` and restart.

The `tempest` CLI reads the environment, the env file (where supported), the
stored database setting, and defaults in that order for its own checks;
`tempest cert` reads the process environment, database, and defaults (it does
not read `/etc/tempest/env`, so pass `BASE_URL` inline when needed).

## All settings

`Restart?` is `yes` when a stored change only takes effect on the next server
start.

| Setting | Type | Default | Restart? | Notes |
|---|---|---|---|---|
| `BASE_URL` | text | `http://local.sandstorm.io` | yes | Canonical URL of the root host. With `https`, plain HTTP requests redirect to HTTPS except `/health`. The host must be a DNS name for `ui-*` grain subdomains; a path is not allowed. |
| `BIND_ADDRESS` | text | empty | yes | Addresses to listen on. Empty binds all interfaces. A comma-separated list creates one listener per entry, e.g. `127.0.0.1,::1` or `0.0.0.0,::`. A lone `::` binds dual-stack. Hostnames are accepted; the port comes from `HTTP_PORT`/`HTTPS_PORT`. |
| `HTTP_PORT` | text | `80` | yes | Port for plain HTTP. Need not match `BASE_URL` (useful behind a reverse proxy). |
| `HTTPS_PORT` | text | `443` | yes | Port for HTTPS. |
| `HTTPS_CERT_FILE` | text | empty | yes | Path to an explicit TLS certificate. With `HTTPS_KEY_FILE`, it takes precedence over stored/ACME certificates. |
| `HTTPS_KEY_FILE` | text | empty | yes | Path to the matching private key. Must have no group/other permissions or Tempest refuses to start. |
| `TRUST_PROXY` | bool | `false` | no | Trust `X-Forwarded-Proto` and `X-Forwarded-Host` from a reverse proxy. Enable only when a proxy is the sole path to Tempest; see [TLS](tls.md). |
| `SMTP_HOST` | text | empty | no | SMTP relay host for login links, invite emails, digests, and app email. |
| `SMTP_PORT` | text | empty | no | SMTP relay port (or service name such as `smtp`). Implicit TLS on port 465 is not supported; use a relay reachable over plain SMTP or a local TLS-terminating relay. |
| `SMTP_USERNAME` | text | empty | no | Sender address (`From` and envelope sender) and SMTP AUTH user. Required for email to be considered configured. |
| `SMTP_PASSWORD` | text | empty | no | SMTP AUTH password. Write-only; displayed as `<set>`. |
| `GOOGLE_CLIENT_ID` | text | empty | yes | Google OAuth client id. With the secret, enables "log in with Google". Changing it breaks links to existing Google credentials (they are keyed by Google's `sub`). |
| `GOOGLE_CLIENT_SECRET` | text | empty | yes | Google OAuth client secret. Write-only. |
| `GITHUB_CLIENT_ID` | text | empty | yes | GitHub OAuth app client id. With the secret, enables "log in with GitHub". |
| `GITHUB_CLIENT_SECRET` | text | empty | yes | GitHub OAuth client secret. Write-only. |
| `OAUTH_REDIRECT_BASE` | text | empty | yes | External base URL for OAuth callbacks (`<base>/login/{type}/callback`). Defaults to `BASE_URL`. Must exactly match the redirect URI registered with the provider. |
| `ACME_DIRECTORY_URL` | text | `https://acme-v02.api.letsencrypt.org/directory` | yes | ACME directory for automatic certificates. Defaults to Let's Encrypt production. |
| `ACME_DNS_PROVIDER` | text | empty | yes | lego DNS provider name for DNS-01. Setting it enables ACME (with `ACME_EMAIL` and the directory). Provider credentials are read from the process environment, not the database. See [TLS](tls.md). |
| `ACME_EMAIL` | text | empty | yes | Contact address for ACME expiry notices. An empty value logs a warning when ACME is enabled. |
| `ALLOW_PRIVATE_NETWORK` | bool | `false` | no | Let apps holding a network capability reach RFC 1918 / IPv6 unique-local addresses. Loopback, link-local, multicast, unspecified, broadcast, and the server's own addresses are always refused. |
| `DEMO_MODE` | bool | `false` | yes | Enable periodic deletion of user data and the demo banner. Must be explicitly enabled; logs a warning at startup. See [Demo](demo.md). |
| `DEMO_RESET_INTERVAL` | text | `24h` | yes | Go duration string between demo resets (for example `24h`, `1m`). |
| `DEMO_BANNER_TEXT` | text | empty | no | Extra banner text shown by the shell and login/signup pages in demo mode. |
| `DEMO_KEEP_ACCOUNTS` | text | empty | no | Comma-separated account ids, handles, or email addresses that demo resets never delete. |
| `DEMO_RESET_APPS` | bool | `false` | no | Also delete installed app packages during a demo reset. Off by default: packages stay installed and are made global. |
| `OFFLINE_MODE` | bool | `false` | no | Refuse server-initiated outbound fetches and disable ACME unless `ACME_DIRECTORY_URL` is local. The server reads it live except for ACME at startup; the CLI reads it from env, env file, or database. See [Offline](offline.md). |
| `APP_INDEX_URL` | text | empty | no | URL of the signed app-index JSON document. Empty disables the app index. The signature is an inline Ed25519 `"signature"` member (last) verified with `APP_INDEX_PUBLIC_KEY`. See [Offline](offline.md). |
| `APP_INDEX_PUBLIC_KEY` | text | empty | no | Ed25519 public key (hex or base64) that verifies the app index. This is a trust root; changes are audited as `index.key`. It is a public key, so unlike secrets it is displayed normally in `/admin/settings`. |
| `APP_INDEX_MIRROR_DIR` | text | empty | no | Local mirror directory. When set, the index is read from `<dir>/index.json` and icons from `<dir>/icons/<appId>.png`, even in offline mode. |
| `MEMORY_MAX` | text | `2147483648` | no | Default cgroup v2 `memory.max` per grain: bytes, or `max` for unlimited. Read when a container starts; applies to grains started afterwards. A per-grain override on `/admin/grains` wins. Hosts without cgroup v2 run unlimited and log one warning at grain start. |
| `CPU_MAX` | text | `50000 100000` | no | Default cgroup v2 `cpu.max` per grain: `<quota> <period>` (default 50% of one CPU), `max <period>`, or `max`. Read when a container starts; applies to grains started afterwards. Do not set it too low: some apps take 10-20 seconds to boot. |
| `PIDS_MAX` | text | `512` | no | Default cgroup v2 `pids.max` per grain: a positive integer or `max`. Read when a container starts; applies to grains started afterwards. |

## Environment file format

`/etc/tempest/env` is a systemd `EnvironmentFile`, not a shell script. Use one
`KEY=VALUE` per line, without `export`; `$VAR` is not expanded. The installed
`/etc/tempest/env.example` documents the common keys and the ACME/provider
environment variables.
