# Configure

Tempest reads system-wide settings from three layers, highest precedence first:

1. the process environment (under systemd, the keys in `/opt/tempest/tempest.conf`);
2. the `settings` table in the database, written by the admin settings page at
   `/admin/settings`;
3. the schema default in `capnp/settings.capnp`.

The admin page shows each setting's effective value, type, default, and source
(`env`, `db`, or `default`). Because the environment wins, editing a setting in
the admin page appears to do nothing when the same name is set in
`/opt/tempest/tempest.conf`.

Secret settings are write-only in the admin page: their displayed value is
`<set>` or empty, and log output redacts values whose names end in `_SECRET`,
`_PASSWORD`, or `_KEY`.

## Changing settings

- **Environment:** edit `/opt/tempest/tempest.conf`, then restart with
  `sudo tempest restart`. The file is read only by the systemd unit
  (`EnvironmentFile=-/opt/tempest/tempest.conf`); it is optional.
- **Database:** use `/admin/settings`. Changes to live-editable settings apply
  on the next request or check. The server **rejects** a change to a
  restart-required setting in this page (HTTP 400). To change a
  restart-required setting, set it in `/opt/tempest/tempest.conf` and restart.

The `tempest` CLI reads the environment, the env file (where supported), the
stored database setting, and defaults in that order for its own checks;
`tempest cert` reads the process environment, database, and defaults (it does
not read `/opt/tempest/tempest.conf`, so pass `BASE_URL` inline when needed).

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
| `HTTP3_ENABLED` | bool | `false` | yes | Also serve HTTP/3 (QUIC) on a UDP listener on every `BIND_ADDRESS` at the same numeric port as `HTTPS_PORT`. Requires an HTTPS listener; without one Tempest logs a warning and binds no UDP listener. The UDP port is a separate public UDP port, so open it in the firewall and NAT (HTTP/3 clients fall back to HTTP/2 over TCP when UDP is unreachable). WebSocket `/_capnp-api` still uses TCP. See [TLS](tls.md#http3-and-quic). |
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
| `OIDC_ENABLED` | bool | `false` | yes | Enable the generic OpenID Connect login provider. Requires `OIDC_ISSUER_URL`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, and a redirect base (`OAUTH_REDIRECT_BASE` or `BASE_URL`). Disabled or incomplete settings log one startup warning and install no `/login/oidc` route. |
| `OIDC_ISSUER_URL` | text | empty | yes | OpenID Connect issuer URL. Used to fetch `<issuer>/.well-known/openid-configuration` when the explicit endpoint settings are empty, to validate the ID token `iss` claim, and to scope stored credentials (`<issuer>|<sub>`). Only `http`/`https` URLs are accepted. |
| `OIDC_CLIENT_ID` | text | empty | yes | Generic OIDC client id. Changing it breaks links to existing OIDC credentials, which are scoped to the issuer plus the provider `sub`. |
| `OIDC_CLIENT_SECRET` | text | empty | yes | Generic OIDC client secret. Write-only; never logged. |
| `OIDC_SCOPES` | text | `openid profile email` | yes | Space-separated scopes requested from the OIDC provider. |
| `OIDC_AUTHORIZATION_ENDPOINT` | text | empty | yes | Optional explicit OIDC authorization endpoint; when empty it is read from the issuer's discovery document. Only `http`/`https` URLs are accepted. |
| `OIDC_TOKEN_ENDPOINT` | text | empty | yes | Optional explicit OIDC token endpoint; when empty it is read from the issuer's discovery document. Only `http`/`https` URLs are accepted. |
| `OIDC_USERINFO_ENDPOINT` | text | empty | yes | Optional explicit OIDC userinfo endpoint; when empty it is read from the issuer's discovery document. Only `http`/`https` URLs are accepted. |
| `OIDC_JWKS_ENDPOINT` | text | empty | yes | Optional explicit OIDC JWKS endpoint; when empty it is read from the issuer's discovery document. ID-token signatures are verified against these keys. Only `http`/`https` URLs are accepted. |
| `OIDC_DISPLAY_NAME` | text | empty | yes | Label shown on the OIDC login and signup buttons. Defaults to `OpenID Connect` when empty. |
| `LDAP_ENABLED` | bool | `false` | yes | Enable the LDAP login provider. Requires `LDAP_URL` and `LDAP_BASE_DN` (plus `LDAP_BIND_PASSWORD` when `LDAP_BIND_DN` is set). Disabled or invalid settings log one startup warning and install no `/login/ldap` route. |
| `LDAP_URL` | text | empty | yes | Directory URL, `ldap://host[:port]` or `ldaps://host[:port]`. A plain `ldap://` URL is refused unless `LDAP_STARTTLS=true` or `LDAP_ALLOW_INSECURE=true` is set. Certificates are checked against the system roots. |
| `LDAP_STARTTLS` | bool | `false` | yes | Request StartTLS on an `ldap://` connection before binding. Ignored for `ldaps://`. |
| `LDAP_ALLOW_INSECURE` | bool | `false` | yes | Permit a plaintext bind on `ldap://` without StartTLS. Off by default; enabling it logs one startup warning because passwords cross the network unencrypted. |
| `LDAP_BIND_DN` | text | empty | yes | Optional service-account DN used to search for the user entry before binding as that user. Empty means a direct bind as `<LDAP_UID_ATTR>=<username>,<LDAP_BASE_DN>`. |
| `LDAP_BIND_PASSWORD` | text | empty | yes | Password for `LDAP_BIND_DN`. Write-only; never logged. |
| `LDAP_BASE_DN` | text | empty | yes | Base DN for user and attribute searches. |
| `LDAP_USER_FILTER` | text | empty | yes | User search filter. Must contain `{{username}}`, replaced with the submitted name escaped as an LDAP filter value (raw input is never spliced in). Empty means `(<LDAP_UID_ATTR>={{username}})`. |
| `LDAP_UID_ATTR` | text | `uid` | yes | Attribute holding the login name (also used for direct binds). |
| `LDAP_EMAIL_ATTR` | text | `mail` | yes | Attribute holding the user's email address. Over a TLS-protected bind (or with `LDAP_ALLOW_INSECURE=true`) a matching address may link to an existing account. |
| `LDAP_DISPLAY_NAME_ATTR` | text | `cn` | yes | Attribute holding the user's display name. |
| `LDAP_GROUPS_ATTR` | text | `memberOf` | yes | Multi-valued attribute listing the user's groups. Values are matched exactly against the `/admin/ldap` group-to-role mappings. |
| `SAML_ENABLED` | bool | `false` | yes | Enable the SAML 2.0 login provider. Configure either IdP metadata (`SAML_IDP_METADATA_URL` or `SAML_IDP_METADATA_FILE`) or the explicit `SAML_IDP_ENTITY_ID` + `SAML_IDP_SSO_URL` + `SAML_IDP_CERT` triple. Disabled, incomplete or invalid settings log one startup warning and install no `/login/saml` route (an enabled configuration failure is also audited as `saml.config`). Signatures are mandatory; there is no allow-unsigned switch. |
| `SAML_IDP_METADATA_URL` | text | empty | yes | IdP metadata XML URL (`http`/`https`, no URL credentials). Fetched lazily on the first login and cached for one hour. Mutually exclusive with `SAML_IDP_METADATA_FILE` and with the explicit triple. |
| `SAML_IDP_METADATA_FILE` | text | empty | yes | Local path to the IdP metadata XML. Read lazily on the first login and cached for one hour. Mutually exclusive with `SAML_IDP_METADATA_URL` and with the explicit triple. |
| `SAML_IDP_ENTITY_ID` | text | empty | yes | The IdP's entityID. Required in explicit mode; with metadata it is optional and, when set, must equal the metadata's entityID. |
| `SAML_IDP_SSO_URL` | text | empty | yes | Explicit IdP Single Sign-On URL (HTTP-Redirect binding), used only in explicit mode. |
| `SAML_IDP_CERT` | text | empty | yes | Explicit IdP signing certificate (PEM or base64 DER), used only in explicit mode. Public certificate only. |
| `SAML_SP_ENTITY_ID` | text | empty | yes | The SP's entityID. Empty defaults to `<BASE_URL>/saml/metadata`, which is also the SP metadata route. The ACS callback is `<BASE_URL>/login/saml/callback`. |
| `SAML_NAMEID_ATTR` | text | empty | yes | Attribute carrying the stable subject identifier. Empty uses the assertion's Subject NameID (transient NameIDs are rejected). Credentials are scoped as `<IdP entityID>|<value>`. |
| `SAML_EMAIL_ATTR` | text | `email` | yes | Attribute carrying the user's email address. A signed assertion's address is authoritative for account linking (like a TLS LDAP bind). |
| `SAML_DISPLAY_NAME_ATTR` | text | `displayName` | yes | Attribute carrying the user's display name. |
| `SAML_GROUPS_ATTR` | text | `groups` | yes | Multi-valued attribute listing the user's groups. Values are matched exactly against the shared `/admin/ldap` group-to-role mappings. |
| `INBOUND_MAIL_DOMAIN` | text | empty | yes | Domain that grain inbound-mail addresses are created under (`<random>@<domain>`). Empty disables all inbound mail and the SMTP listener; revoked addresses still stop resolving when a domain is configured. Changing it starts/stops the listener on the next restart. |
| `INBOUND_EMAIL_ENABLED` | bool | `false` | no | Enable inbound mail. Defaults to false unless `INBOUND_MAIL_DOMAIN` is set (an unset flag then means enabled); an explicit `false` keeps inbound mail off even when a domain is configured. Read live. |
| `INBOUND_EMAIL_MAX_MESSAGES` | text | `1000` | no | Maximum number of stored messages per mailbox; the oldest are evicted first. |
| `INBOUND_EMAIL_MAX_BYTES` | text | `536870912` | no | Maximum stored message bytes per mailbox (default 500 MiB); the oldest are evicted first. |
| `INBOUND_SMTP_LISTEN` | text | `127.0.0.1:2525` | yes | Address and port for the inbound SMTP listener (`host:port`). Loopback by default; binding a non-loopback address logs a warning because Tempest does not validate SPF, DKIM, or DMARC. See [Inbound mail](#inbound-mail). |
| `INBOUND_SMTP_TLS_CERT_FILE` | text | empty | yes | PEM certificate for optional STARTTLS on the inbound SMTP listener. Set together with `INBOUND_SMTP_TLS_KEY_FILE`. |
| `INBOUND_SMTP_TLS_KEY_FILE` | text | empty | yes | PEM private key for optional STARTTLS on the inbound SMTP listener. Set together with `INBOUND_SMTP_TLS_CERT_FILE`. |
| `ACME_DIRECTORY_URL` | text | `https://acme-v02.api.letsencrypt.org/directory` | yes | ACME directory for automatic certificates. Defaults to Let's Encrypt production. |
| `ACME_DNS_PROVIDER` | text | empty | yes | lego DNS provider name for DNS-01. Setting it enables ACME (with `ACME_EMAIL` and the directory). Provider credentials are read from the process environment, not the database. See [TLS](tls.md). |
| `ACME_EMAIL` | text | empty | yes | Contact address for ACME expiry notices. An empty value logs a warning when ACME is enabled. |
| `ALLOW_PRIVATE_NETWORK` | bool | `false` | no | Let apps holding a network capability reach RFC 1918 / IPv6 unique-local addresses. Loopback, link-local, multicast, unspecified, broadcast, and the server's own addresses are always refused. |
| `INSTALL_URL_ALLOW_PRIVATE_NETWORK` | bool | `false` | no | Let install-by-URL reach RFC 1918 / IPv6 unique-local addresses (for example an internal package mirror). Loopback, link-local (including metadata endpoints), multicast, unspecified, broadcast, and the server's own addresses are always refused. Off by default, read live, and separate from `ALLOW_PRIVATE_NETWORK`, which install-by-URL still ignores. |
| `DEV_LOGIN_ENABLED` | bool | `false` | no | Enable the passwordless dev login at `/login/dev`, where the entered name is the credential. Off by default so an exposed instance does not accept passwordless logins; set to `true` only for development or testing. Read per request. |
| `DEMO_MODE` | bool | `false` | yes | Enable periodic deletion of user data and the demo banner. Must be explicitly enabled; logs a warning at startup. See [Demo](demo.md). |
| `DEMO_RESET_INTERVAL` | text | `24h` | yes | Go duration string between demo resets (for example `24h`, `1m`). |
| `DEMO_BANNER_TEXT` | text | empty | no | Extra banner text shown by the shell and login/signup pages in demo mode. |
| `DEMO_KEEP_ACCOUNTS` | text | empty | no | Comma-separated account ids, handles, or email addresses that demo resets never delete. |
| `DEMO_RESET_APPS` | bool | `false` | no | Also delete installed app packages during a demo reset. Off by default: packages stay installed and are made global. |
| `OFFLINE_MODE` | bool | `false` | no | Refuse server-initiated outbound fetches and disable ACME unless `ACME_DIRECTORY_URL` is local. The server reads it live except for ACME at startup; the CLI reads it from env, env file, or database. See [Offline](offline.md). |
| `APP_INDEX_URL` | text | empty | no | URL of the app-index JSON document. Empty disables the app index. In `signed` format the signature is an inline Ed25519 `"signature"` member (last) verified with `APP_INDEX_PUBLIC_KEY`; entries may optionally carry `packageId` and numeric `appVersion` (the package hash ID and `manifest.appVersion`, validated and covered by the signature) to enable up-to-date marking and skipping same-version installs. In `sandstorm-market` format the index is the legacy unsigned index, must be `https`, and derives the same metadata from `packageId`/`versionNumber`. See [Offline](offline.md). |
| `APP_INDEX_FORMAT` | text | `signed` | no | Format of the document at `APP_INDEX_URL`: `signed` (default; inline Ed25519 signature verified with `APP_INDEX_PUBLIC_KEY`) or `sandstorm-market` (the unsigned legacy Sandstorm App Market index, e.g. `https://apps.sandstorm.org/apps/index.json`, packages and icons derived from the index origin and each `.spk` still verified by its own signature). Any other value is a configuration error. |
| `APP_INDEX_PUBLIC_KEY` | text | empty | no | Ed25519 public key (hex or base64) that verifies the signed app index. This is a trust root; changes are audited as `index.key`. It is a public key, so unlike secrets it is displayed normally in `/admin/settings`. Not used in `sandstorm-market` format. |
| `APP_INDEX_MIRROR_DIR` | text | empty | no | Local mirror directory. When set, the index is read from `<dir>/index.json` and icons from `<dir>/icons/<appId>.{png,svg,jpg,jpeg,webp}`, even in offline mode. |
| `MEMORY_MAX` | text | `2147483648` | no | Default cgroup v2 `memory.max` per grain: bytes, or `max` for unlimited. Read when a container starts; applies to grains started afterwards. A per-grain override on `/admin/grains` wins. Hosts without cgroup v2 run unlimited and log one warning at grain start. |
| `CPU_MAX` | text | `50000 100000` | no | Default cgroup v2 `cpu.max` per grain: `<quota> <period>` (default 50% of one CPU), `max <period>`, or `max`. Read when a container starts; applies to grains started afterwards. Do not set it too low: some apps take 10-20 seconds to boot. |
| `PIDS_MAX` | text | `512` | no | Default cgroup v2 `pids.max` per grain: a positive integer or `max`. Read when a container starts; applies to grains started afterwards. |
| `DISK_QUOTA_BYTES` | text | `1073741824` | no | Default per-grain disk quota in bytes, or `max` for unlimited (default 1 GiB). A per-grain override on `/admin/grains` wins. The quota is enforced with a filesystem project quota when the grains filesystem is mounted with project quota support; otherwise the server measures every grain every 5 minutes and refuses new sessions and non-read app requests once usage reaches the limit. See [Disk quotas](#disk-quotas-and-the-filesystem). |
| `TRANSFERS_ENABLED` | bool | `true` | no | Enable server-to-server grain transfers. When false, outgoing token creation and incoming pulls are refused. Read live. See [Grain transfers](transfers.md). |
| `TRANSFERS_ALLOW_PRIVATE` | bool | `false` | no | Let transfer peers reach RFC 1918 / IPv6 unique-local addresses. Separate from `ALLOW_PRIVATE_NETWORK`; loopback, link-local, multicast, unspecified, broadcast, and the server's own addresses are always refused. Read live. |
| `TRANSFERS_MAX_BYTES` | text | `2147483648` | no | Maximum size of one transferred grain backup in bytes (default 2 GiB). An invalid value falls back to the default with a warning. Read live. |
| `TRANSFERS_MAX_ACTIVE` | text | `1` | no | Maximum concurrent incoming transfers per account. Further requests answer 429. An invalid value falls back to the default. Read live. |
| `TRANSFERS_ALLOWED_HOSTS` | text | empty | no | Optional comma-separated allowlist of transfer peer hosts (`host` or `host:port`, case-insensitive) for incoming sources and outgoing destinations. Empty allows any host the transfer SSRF policy permits. Read live. |
| `GRAIN_STANDBY_ENABLED` | bool | `true` | no | Suspend idle grains after `GRAIN_STANDBY_TIMEOUT` and release their container, waking them transparently on the next request. Grains with a `stayAwake` lease, an in-flight request or a running scheduled job stay running. Set to `false` to disable grain standby. Read live by the standby sweep. |
| `GRAIN_STANDBY_TIMEOUT` | text | `30m` | no | Idle duration before a grain is suspended, as a Go duration string (for example `30m`, `2h`). Bounded to `1m`..`24h`; an empty or invalid value uses the default with a warning. A per-grain override on the grain settings page (or `/admin/grains`) wins. Read live by the standby sweep. |
| `API_TOKEN_LEGACY_AUTH` | bool | `false` | no | Accept legacy Sandstorm WebKey token delivery on token hosts (`<token>.<root>`): HTTP `Basic` with the token as the password and the `/.sandstorm-token/<token>/<path>` path prefix (stripped before the app sees the request). Off by default. The token must match the host label, must be a host-delivery token, and the root host never accepts these forms; query-string tokens are not supported. Denied attempts are audited as `apitoken.denied` without the raw token. Read live. |
| `UPDATE_CHANNEL` | text | `stable` | no | Default release channel for `tempest check-update` and `tempest update`: `stable` or `beta`. Resolution order is `--channel`, `TEMPEST_UPDATE_CHANNEL`, this setting (env file or database), the build-time default channel, then `stable`. Any other value is a configuration error. |
| `UPDATE_MANIFEST_URL` | text | empty | no | Default signed release manifest URL for `tempest check-update` and `tempest update`; `{channel}` is replaced with the resolved channel. Empty means none is configured, so the first check needs `--manifest-url` (or `TEMPEST_MANIFEST_URL`). Resolution order is `--manifest-url`, `TEMPEST_MANIFEST_URL`, this setting (env file or database), then the build-time pinned URL. |

## Grain transfers

Server-to-server grain transfers use short-lived bearer tokens and the
Sandstorm-compatible grain backup layout. `TRANSFERS_ENABLED` is the master
switch; `TRANSFERS_ALLOWED_HOSTS`, `TRANSFERS_ALLOW_PRIVATE`,
`TRANSFERS_MAX_BYTES` and `TRANSFERS_MAX_ACTIVE` bound who can be contacted and
how much can move. Tokens are shown once, stored only as a SHA-256 hash
(outgoing) or sealed under the session key (incoming), and never logged. Both
servers need compatible app packages installed; transfers do not import
sharing. See [Grain transfers](transfers.md) for the protocol, firewall and
reachability notes, and audit actions.

## Grain standby

Idle grains are suspended after `GRAIN_STANDBY_TIMEOUT` (default 30 minutes,
bounded to 1 minute..24 hours): the sweep stops the grain's container and
releases its process and cgroup resources, then the next authorized request
starts it again transparently. Suspension never deletes grain data, the grain's
database row, or active sessions. A grain is idle only when it has no request
in flight, no `stayAwake` lease and no running scheduled job; an open browser
tab with no request does not keep it awake.

A per-grain timeout or disable override wins over the server-wide settings. The
grain owner edits or clears it in the shell's grain settings panel (blank
timeout and "Use server default" revert to the server defaults); an admin can
edit it on `/admin/grains`. The shell's grain list and open-grain tabs show
"Running" or "Asleep" for each grain, and the settings panel shows the live
state plus the server defaults. Admins change the server-wide defaults
(`GRAIN_STANDBY_ENABLED` and `GRAIN_STANDBY_TIMEOUT`) on `/admin/settings`; the
grain settings panel links admins there. Set `GRAIN_STANDBY_ENABLED=false` to
turn standby off. `/admin/resources` summarises the running and asleep counts
and the last sweep result. Shutting down the server releases all containers
normally rather than suspending grains one by one.

## Disk quotas and the filesystem

Every grain has a disk quota (`DISK_QUOTA_BYTES`, default 1 GiB, with a
per-grain override on `/admin/grains`). Tempest prefers a hard filesystem
project quota and falls back to a periodic size check:

- **Filesystem project quotas (preferred).** When the filesystem holding
  `<localstatedir>/sandstorm/grains` is mounted with project quota support,
  Tempest assigns each grain a project id and a hard quota. The kernel then
  refuses writes past the quota (`EDQUOT`) even in a running app, and
  `UiView.Controller.getUsage` reports `diskQuotaEnforced = true`. The server
  runs unprivileged; the privileged project ioctls are performed by
  `tempest-sandbox-launcher` (which carries `CAP_SYS_ADMIN`).
- **Size-check fallback.** On any other filesystem the server walks every
  grain's sandbox every 5 minutes, records the measured usage, and marks the
  grain over quota when usage reaches the limit. While over quota, new
  sessions (a new browser tab or any first session for a grain) are refused
  with HTTP 507 and a clear message, and non-read app requests (POST, PUT,
  DELETE, WebDAV writes, ...) are refused with 507; GET/HEAD/OPTIONS stay
  available so the user can open the app and delete data. Reads of the shell
  and the grain page keep working. A running app is never killed for being
  over quota.

A hard quota needs a filesystem that supports project quotas. For a fresh
filesystem dedicated to grain data (the example uses the default
`--localstatedir`, `/opt/tempest/var`; substitute your own path if you
changed it):

```sh
# ext4: create with the project feature and mount with prjquota
mkfs.ext4 -O project /dev/yourvg/grains
# /etc/fstab:
# /dev/yourvg/grains  /opt/tempest/var/sandstorm/grains  ext4  defaults,prjquota  0 2
mount -o prjquota /opt/tempest/var/sandstorm/grains

# XFS: create and mount with pquota
mkfs.xfs -f /dev/yourvg/grains
# /etc/fstab:
# /dev/yourvg/grains  /opt/tempest/var/sandstorm/grains  xfs  defaults,pquota  0 2
mount -o pquota /opt/tempest/var/sandstorm/grains
```

Then restart Tempest. Project quota accounting is not retroactive for data
written before the option was enabled, so enable it before creating grains (or
expect the size-check fallback until the grains are re-tagged). Check the
mount options with
`findmnt -no OPTIONS /opt/tempest/var/sandstorm/grains`; Tempest
reads `/proc/self/mountinfo` and looks for `prjquota` (ext4) or `pquota`
(XFS).

In fallback mode the measured usage can lag by up to one 5-minute tick: a
grain can write past its quota between measurements, and the refusal takes
effect at the next tick. The grain page in the shell and `/admin/grains` show
the measured usage, the effective limit, and whether the filesystem project
quota is enforcing it.

## Inbound mail

Inbound mail is opt-in: set `INBOUND_MAIL_DOMAIN` to the domain you delegate to
Tempest (for example `mail.example.com`) and make sure inbound mail is not
disabled by `INBOUND_EMAIL_ENABLED=false`. Tempest then runs an SMTP listener
on `INBOUND_SMTP_LISTEN` (loopback `127.0.0.1:2525` by default) and accepts
mail for the per-grain addresses `<random>@<domain>`. Putting a filtering MTA
in front and forwarding to that listener is the expected deployment.

The listener is **not** a full mailbox server:

- It performs no SPF, DKIM, or DMARC validation. Your upstream MTA must
  authenticate and filter mail before forwarding it to Tempest.
- It requires no SMTP authentication and never accepts plaintext passwords;
  enable STARTTLS by setting `INBOUND_SMTP_TLS_CERT_FILE` and
  `INBOUND_SMTP_TLS_KEY_FILE` together.
- It refuses recipient domains other than `INBOUND_MAIL_DOMAIN` (no open
  relay) and answers unknown, revoked, and disabled local parts identically
  with 550. Messages from a sender whose envelope domain equals
  `INBOUND_MAIL_DOMAIN` are refused.
- Limits: 25 MiB per message, 100 recipients per transaction, one message per
  second per envelope sender, and 5 concurrent sessions. Over-limit messages
  get 552; temporary storage failures get 451 and leave no rows or files.
- Binding a non-loopback address logs a warning at startup.

An accepted message is stored as raw `message/rfc822`, delivered to the app
through the Sandstorm `HackEmailSession` receive capability (best effort; a
failed app delivery never rejects the SMTP transaction), and recorded as an
unread activity row. Access it through the session-authenticated routes:

- `GET /grain/{id}/mail` lists message metadata;
- `GET /grain/{id}/mail/{messageId}` returns the raw message as an attachment
  (`message/rfc822`, `Content-Disposition: attachment`, `nosniff`) and never
  changes read state;
- `POST /grain/{id}/mail/{messageId}/read` and
  `DELETE /grain/{id}/mail/{messageId}` mark read / delete, and require the
  session's `X-Tempest-CSRF` header.

Messages and addresses are part of the configured `INBOUND_EMAIL_MAX_*`
storage limits; the oldest messages are evicted first. A grain owner can
create, rotate, or disable the address from the grain's **Settings** page in
the shell (the **Inbound email** panel) or through the owner-only routes
`/grain/{id}/mailbox` (see [Sharing](sharing.md)). Admins can inspect listener
status, storage counts, TLS mode and the last start/stop records, and change
the enable flag or storage caps, on `/admin/mail`. Disabling inbound mail there
stops the listener immediately; changing the domain, bind address or TLS files
still requires a restart.

## Admin system-log download

The admin panel has a **System log** page at `/admin/logs` (no setting is
required). It offers a **Download system log** button that mints a short-lived
single-use token and downloads a bounded plain-text copy of the server log: at
most the last 1000 lines or 256 KiB from `journalctl -u tempest`, falling back
to the server's own in-memory stdout buffer when journald is not available
(for example under sysvinit). The token is valid for five minutes, bound to the
administrator's session, consumed on first use (even if streaming fails), and
never logged or audited. Minting is rate-limited per admin, simultaneous
downloads are capped, and both minting and downloading write `log.token` and
`log.download` audit rows. See [Troubleshooting](troubleshoot.md#logs).

## Environment file format

`/opt/tempest/tempest.conf` is a systemd `EnvironmentFile`, not a shell script. Use one
`KEY=VALUE` per line, without `export`; `$VAR` is not expanded. The installed
`/opt/tempest/tempest.conf.example` documents the common keys and the ACME/provider
environment variables.
