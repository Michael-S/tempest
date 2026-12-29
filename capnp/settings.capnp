@0xdf25727aa20cb09f;
# This schema deals with settings, both system wide (adminSettings)
# and per user/per grain and such (TODO).
#
# TODO: we will want to support storing settings in the database;
# describe the semantics of that. Currently it is not implemented.

using Go = import "/go.capnp";
using Schema = import "/capnp/schema.capnp";

$Go.package("settings");
$Go.import("zenhack.net/go/tempest/capnp/settings");

struct Setting {
  # Specification of a setting

  name @0 :Text;
  # Name of the setting. For admin/system-wide settings,
  # if a variable by this name is set in the environment
  # it overrides other sources.

  type @1 :Schema.Type; # expected type of the setting

  default @2 :Schema.Value;
  # default value of the setting, used if no other sources
  # specify a value.
}

const adminSettings: List(Setting) = [
  # system wide settings, which require admin access to read or modify

  ( # URL for the acme directory to use to obtain TLS certs.
    # Defaults to Let's Encrypt's production directory.
    name = "ACME_DIRECTORY_URL",
    type = (text = void),
    default = (text = "https://acme-v02.api.letsencrypt.org/directory"),
  ),
  ( # DNS provider to use for acme; see https://go-acme.github.io/lego/dns/
    # for a list of valid providers.  Setting this (with ACME_EMAIL and
    # ACME_DIRECTORY_URL) enables automatic wildcard certificate acquisition
    # over DNS-01.  The provider's own credentials (e.g. AWS_ACCESS_KEY_ID)
    # are read by lego from the process environment, NOT from the database:
    # put them in the service's env file.
    name = "ACME_DNS_PROVIDER",
    type = (text = void),
  ),
  ( # Email address to use for acme protocol.
    name = "ACME_EMAIL",
    type = (text = void),
  ),

  ( # The main URL for the Tempest web interface. If the URL scheme is https,
    # all plain http requests will be redirected to the https URL.
    name = "BASE_URL",
    type = (text = void),
    default = (text = "http://local.sandstorm.io"),
  ),
  ( # Addresses on which to listen for HTTP and HTTPS.  Empty means all
    # interfaces (the default).  A comma-separated list binds one listener per
    # entry, e.g. "127.0.0.1,::1" or "0.0.0.0,::".  Examples: "127.0.0.1",
    # "0.0.0.0", "::", "[::]", "2001:db8::1".  Hostnames are also accepted;
    # the port comes from HTTP_PORT/HTTPS_PORT, never from this value.
    name = "BIND_ADDRESS",
    type = (text = void),
    default = (text = ""),
  ),
  ( # Port to listen on for regular (non-encrypted) HTTP.
    # Note this these *does not* need to agree with `BASE_URL`, which can be
    # useful if you're putting Tempest behind a reverse proxy.
    name = "HTTP_PORT",
    type = (text = void),
    default = (text = "80"),
  ),
  ( # Port to listen on for HTTPS. The same comments above regarding `BASE_URL` apply.
    name = "HTTPS_PORT",
    type = (text = void),
    default = (text = "443"),
  ),
  ( # Path to HTTPS cert file. If this is omitted, Tempest will not listen for
    # HTTPS connections.
    name = "HTTPS_CERT_FILE",
    type = (text = void),
  ),
  ( # Path to a file containing the HTTPS private key. If this is omitted, Tempest
    # will not listen for HTTPS connections. This file must be readable only by its
    # owner, or Tempest will refuse to start.
    name = "HTTPS_KEY_FILE",
    type = (text = void),
  ),
  ( # when sending email, SMTP server to connect to.
    name = "SMTP_HOST",
    type = (text = void),
  ),
  ( # port on `SMTP_HOST` to connect to. Can be a numeric port or a string
    # like "smtp".
    name = "SMTP_PORT",
    type = (text = void),
  ),
  ( # email address to send mail from
    name = "SMTP_USERNAME",
    type = (text = void),
  ),
  ( # password to use when authenticating with the SMTP server
    name = "SMTP_PASSWORD",
    type = (text = void),
  ),

  ( # Google OAuth client id. Setting this (with GOOGLE_CLIENT_SECRET)
    # enables "log in with Google". Changing the client id breaks every
    # existing link: credentials are scoped to Google's `sub`, which is
    # stable only per client id, so users must re-link.
    name = "GOOGLE_CLIENT_ID",
    type = (text = void),
  ),
  ( # Google OAuth client secret. Never logged; see internal/server/logging.
    name = "GOOGLE_CLIENT_SECRET",
    type = (text = void),
  ),
  ( # GitHub OAuth app client id. Setting this (with GITHUB_CLIENT_SECRET)
    # enables "log in with GitHub".
    name = "GITHUB_CLIENT_ID",
    type = (text = void),
  ),
  ( # GitHub OAuth app client secret. Never logged.
    name = "GITHUB_CLIENT_SECRET",
    type = (text = void),
  ),
  ( # External base URL used to build OAuth callback URLs
    # (<base>/login/{type}/callback). Defaults to BASE_URL. Set it when a
    # reverse proxy exposes Tempest under a different URL than BASE_URL, e.g.
    # when BASE_URL has no port but the proxy listens on one. It must match
    # the redirect URI registered with the provider exactly.
    name = "OAUTH_REDIRECT_BASE",
    type = (text = void),
  ),

  ( # Trust X-Forwarded-Proto and X-Forwarded-Host from a reverse proxy that
    # terminates TLS in front of Tempest.  When false (the default) those
    # headers are ignored; trusting them from an exposed port lets any client
    # spoof its scheme and host.
    name = "TRUST_PROXY",
    type = (bool = void),
    default = (bool = false),
  ),

  ( # Allow apps holding a network capability to reach private addresses
    # (RFC 1918 and IPv6 unique-local, fc00::/7), e.g. a NAS or an intranet
    # host on the server's own LAN. Off by default: on a shared server those
    # ranges are other tenants' services, not the user's network. Loopback,
    # link-local, multicast, unspecified, the limited broadcast address and
    # the server's own interface addresses are always refused.
    name = "ALLOW_PRIVATE_NETWORK",
    type = (bool = void),
    default = (bool = false),
  ),

  ( # Let install-by-URL reach private addresses (RFC 1918 and IPv6
    # unique-local, fc00::/7), e.g. a package mirror on the server's LAN.
    # Off by default. Loopback, link-local (including metadata endpoints),
    # multicast, unspecified, the limited broadcast address and the server's
    # own interface addresses are always refused. This does not affect app
    # network capabilities, and ALLOW_PRIVATE_NETWORK is still not honoured
    # for install-by-URL.
    name = "INSTALL_URL_ALLOW_PRIVATE_NETWORK",
    type = (bool = void),
    default = (bool = false),
  ),

  ( # Enable the dev login at /login/dev, where the entered name is the
    # credential and no password is required. Off by default so an exposed
    # instance does not accept passwordless logins; enable only for
    # development or testing. Read per request so a stored change applies
    # immediately.
    name = "DEV_LOGIN_ENABLED",
    type = (bool = void),
    default = (bool = false),
  ),

  ( # Enable demo mode (M5-07): the server deletes all user data on a
    # schedule and shows a banner. It is off by default and must be turned
    # on explicitly so it can never be enabled by accident.
    name = "DEMO_MODE",
    type = (bool = void),
    default = (bool = false),
  ),
  ( # How often demo mode resets user data, as a Go duration string
    # (e.g. "24h", "1m"). Read at startup.
    name = "DEMO_RESET_INTERVAL",
    type = (text = void),
    default = (text = "24h"),
  ),
  ( # Banner text shown by the shell and the login/signup pages in demo
    # mode, in addition to the "resets every ..." notice.
    name = "DEMO_BANNER_TEXT",
    type = (text = void),
  ),
  ( # Comma-separated account ids, handles or email addresses that demo
    # resets must never delete. Admins that existed when the server started
    # are kept automatically; this list keeps additional accounts too.
    name = "DEMO_KEEP_ACCOUNTS",
    type = (text = void),
  ),
  ( # Also uninstall every app package during a demo reset. Off by default:
    # packages stay installed so the demo always has apps to try.
    name = "DEMO_RESET_APPS",
    type = (bool = void),
    default = (bool = false),
  ),
  ( # Offline mode (M5-07): refuse server-initiated outbound fetches
    # (update checks, the app index) and disable ACME unless
    # ACME_DIRECTORY_URL points at a local directory.
    name = "OFFLINE_MODE",
    type = (bool = void),
    default = (bool = false),
  ),

  ( # URL of the app-index JSON document (M6-01a). Empty means the
    # app index is disabled: the market has no remote catalogue to read.
    # Only http(s) URLs are accepted in the default "signed" format; the
    # "sandstorm-market" format requires https (M11-01).
    name = "APP_INDEX_URL",
    type = (text = void),
    default = (text = ""),
  ),
  ( # Format of the app-index JSON document at APP_INDEX_URL (M11-01).
    # "signed" (default) requires the inline Ed25519 signature verified
    # with APP_INDEX_PUBLIC_KEY. "sandstorm-market" consumes the legacy
    # unsigned Sandstorm App Market index (for example
    # https://apps.sandstorm.org/apps/index.json): package and icon URLs
    # are derived from the index origin, and each package's own signature
    # is still verified at install. Any other value is a configuration
    # error.
    name = "APP_INDEX_FORMAT",
    type = (text = void),
    default = (text = "signed"),
  ),
  ( # Ed25519 public key that verifies APP_INDEX_URL's inline signature,
    # hex or base64. This is a trust root: an admin who can change it can
    # make any index look valid, so changes are written to the audit log.
    # Not used by the "sandstorm-market" format. The public key is not a
    # credential and is displayed normally.
    name = "APP_INDEX_PUBLIC_KEY",
    type = (text = void),
  ),
  ( # Optional local app-index mirror directory (M6-01a). When set, the
    # index is read from <dir>/index.json and icons from
    # <dir>/icons/<appId>.{png,svg,jpg,jpeg,webp} instead of being fetched
    # over the network. Works in OFFLINE_MODE.
    name = "APP_INDEX_MIRROR_DIR",
    type = (text = void),
  ),

  ( # Default cgroup v2 memory.max for each grain (M6-05a): a positive byte
    # count, or "max" for unlimited. Read when a container starts, so a
    # change applies to grains started afterwards; a per-grain override on
    # /admin/grains wins. Default is 2 GiB.
    name = "MEMORY_MAX",
    type = (text = void),
    default = (text = "2147483648"),
  ),
  ( # Default cgroup v2 cpu.max for each grain (M6-05a): "<quota> <period>"
    # (e.g. "50000 100000" for 50% of one CPU), "max <period>", or "max" for
    # unlimited. Read when a container starts; a per-grain override wins.
    # Do not set this too low: some apps take 10-20 seconds to boot.
    name = "CPU_MAX",
    type = (text = void),
    default = (text = "50000 100000"),
  ),
  ( # Default cgroup v2 pids.max for each grain (M6-05a): a positive integer,
    # or "max" for unlimited. Read when a container starts; a per-grain
    # override is not offered (only memory and CPU have columns).
    name = "PIDS_MAX",
    type = (text = void),
    default = (text = "512"),
  ),

  ( # Default per-grain disk quota in bytes (M6-05b), or "max" for unlimited.
    # Default is 1 GiB. A per-grain override on /admin/grains wins. Enforced
    # as a filesystem project quota when the grains directory's filesystem is
    # mounted with project quota support (ext4 prjquota / XFS pquota);
    # otherwise the server measures every grain every 5 minutes, marks a
    # grain over quota, and refuses new sessions and non-read app requests
    # for it.
    name = "DISK_QUOTA_BYTES",
    type = (text = void),
    default = (text = "1073741824"),
  ),

  ( # Serve HTTP/3 (QUIC) on a UDP listener at the same addresses and numeric
    # port as HTTPS_PORT (M15-01). Opt-in and off by default. Requires an
    # HTTPS listener (a certificate pair or a stored/ACME certificate);
    # without one Tempest logs one warning and binds no UDP listener. The UDP
    # port is a separate public port, so open it in the firewall and NAT.
    # WebSocket /_capnp-api still uses TCP. Takes effect on restart.
    name = "HTTP3_ENABLED",
    type = (bool = void),
    default = (bool = false),
  ),

  ( # Enable the generic OpenID Connect login provider (M17-01). Off by
    # default; requires OIDC_ISSUER_URL, OIDC_CLIENT_ID,
    # OIDC_CLIENT_SECRET and a redirect base (OAUTH_REDIRECT_BASE or
    # BASE_URL). All OIDC settings are restart-required: providers are
    # built at startup.
    name = "OIDC_ENABLED",
    type = (bool = void),
    default = (bool = false),
  ),
  ( # OpenID Connect issuer URL. Its
    # <issuer>/.well-known/openid-configuration document supplies the
    # authorization, token, userinfo and JWKS endpoints when the explicit
    # endpoint settings below are empty, and the issuer is checked against
    # the ID token's `iss` claim and used to scope stored credentials
    # (<issuer>|<sub>). Only http(s) URLs are accepted.
    name = "OIDC_ISSUER_URL",
    type = (text = void),
  ),
  ( # Generic OIDC client id. Changing it breaks links to existing OIDC
    # credentials, which are scoped to the issuer plus the provider `sub`.
    name = "OIDC_CLIENT_ID",
    type = (text = void),
  ),
  ( # Generic OIDC client secret. Never logged.
    name = "OIDC_CLIENT_SECRET",
    type = (text = void),
  ),
  ( # Space-separated scopes requested from the OIDC provider. The default
    # asks for the identity, profile and verified email.
    name = "OIDC_SCOPES",
    type = (text = void),
    default = (text = "openid profile email"),
  ),
  ( # Optional explicit OIDC authorization endpoint; when empty it is read
    # from OIDC_ISSUER_URL's discovery document. Only http(s) URLs are
    # accepted.
    name = "OIDC_AUTHORIZATION_ENDPOINT",
    type = (text = void),
  ),
  ( # Optional explicit OIDC token endpoint; when empty it is read from
    # OIDC_ISSUER_URL's discovery document. Only http(s) URLs are accepted.
    name = "OIDC_TOKEN_ENDPOINT",
    type = (text = void),
  ),
  ( # Optional explicit OIDC userinfo endpoint; when empty it is read from
    # OIDC_ISSUER_URL's discovery document. Only http(s) URLs are accepted.
    name = "OIDC_USERINFO_ENDPOINT",
    type = (text = void),
  ),
  ( # Optional explicit OIDC JWKS endpoint; when empty it is read from
    # OIDC_ISSUER_URL's discovery document. Only http(s) URLs are accepted.
    name = "OIDC_JWKS_ENDPOINT",
    type = (text = void),
  ),
  ( # Label shown on the generic OIDC login and signup buttons. Defaults to
    # "OpenID Connect" when empty.
    name = "OIDC_DISPLAY_NAME",
    type = (text = void),
  ),

  ( # Enable the LDAP login provider (M17-02). Off by default. Requires
    # LDAP_URL and LDAP_BASE_DN; LDAP_BIND_DN/LDAP_BIND_PASSWORD add a
    # service-account search before the user bind. All LDAP settings are
    # restart-required: the provider is built at startup.
    name = "LDAP_ENABLED",
    type = (bool = void),
    default = (bool = false),
  ),
  ( # Directory URL, ldap://host[:port] or ldaps://host[:port]. Plain ldap://
    # requires LDAP_STARTTLS=true unless LDAP_ALLOW_INSECURE=true is set.
    # Credentials are never sent without TLS unless that explicit override is
    # enabled (which logs one startup warning).
    name = "LDAP_URL",
    type = (text = void),
  ),
  ( # Request StartTLS on an ldap:// connection before binding. Ignored for
    # ldaps://, which is TLS from the first byte.
    name = "LDAP_STARTTLS",
    type = (bool = void),
    default = (bool = false),
  ),
  ( # Allow a plaintext LDAP bind when LDAP_URL is ldap:// and StartTLS is
    # off. Off by default; enabling it logs one startup warning because the
    # user's password crosses the network unencrypted.
    name = "LDAP_ALLOW_INSECURE",
    type = (bool = void),
    default = (bool = false),
  ),
  ( # Optional service-account bind DN used to search for the user before
    # binding as them. Empty means a direct bind as
    # <LDAP_UID_ATTR>=<username>,<LDAP_BASE_DN>.
    name = "LDAP_BIND_DN",
    type = (text = void),
  ),
  ( # Password for LDAP_BIND_DN. Write-only; never logged.
    name = "LDAP_BIND_PASSWORD",
    type = (text = void),
  ),
  ( # Base DN for user and attribute lookup searches.
    name = "LDAP_BASE_DN",
    type = (text = void),
  ),
  ( # LDAP search filter for the user entry. Must contain the placeholder
    # {{username}}, which is replaced with the submitted name escaped as an
    # LDAP filter value (user input is never spliced into the filter raw).
    # Empty means (<LDAP_UID_ATTR>={{username}}).
    name = "LDAP_USER_FILTER",
    type = (text = void),
  ),
  ( # Attribute holding the login name (also used for direct binds as
    # <uid>=<username>,<base DN>).
    name = "LDAP_UID_ATTR",
    type = (text = void),
    default = (text = "uid"),
  ),
  ( # Attribute holding the user's email address. A directory email is
    # authoritative for account linking only over a TLS-protected bind (or
    # when LDAP_ALLOW_INSECURE=true).
    name = "LDAP_EMAIL_ATTR",
    type = (text = void),
    default = (text = "mail"),
  ),
  ( # Attribute holding the user's display name.
    name = "LDAP_DISPLAY_NAME_ATTR",
    type = (text = void),
    default = (text = "cn"),
  ),
  ( # Attribute listing the user's groups (multi-valued, e.g. memberOf).
    # Values are matched exactly against the admin group-role mapping table.
    name = "LDAP_GROUPS_ATTR",
    type = (text = void),
    default = (text = "memberOf"),
  ),

  ( # Enable the SAML 2.0 login provider (M17-03). Off by default. Configure
    # either SAML_IDP_METADATA_URL/SAML_IDP_METADATA_FILE or the explicit
    # SAML_IDP_ENTITY_ID + SAML_IDP_SSO_URL + SAML_IDP_CERT triple. All SAML
    # settings are restart-required: the provider is built at startup.
    # Signatures are mandatory; there is no allow-unsigned switch.
    name = "SAML_ENABLED",
    type = (bool = void),
    default = (bool = false),
  ),
  ( # URL of the IdP's SAML metadata XML (http or https, no credentials).
    # Fetched lazily on the first login and cached for one hour. Mutually
    # exclusive with SAML_IDP_METADATA_FILE and with the explicit triple.
    name = "SAML_IDP_METADATA_URL",
    type = (text = void),
  ),
  ( # Path to a local file holding the IdP's SAML metadata XML. Read lazily
    # on the first login and cached for one hour. Mutually exclusive with
    # SAML_IDP_METADATA_URL and with the explicit triple.
    name = "SAML_IDP_METADATA_FILE",
    type = (text = void),
  ),
  ( # The IdP's entityID. Required in explicit mode; with metadata it is
    # optional and, when set, must equal the metadata's entityID.
    name = "SAML_IDP_ENTITY_ID",
    type = (text = void),
  ),
  ( # Explicit IdP Single Sign-On URL (HTTP-Redirect binding). Used only in
    # explicit mode, together with SAML_IDP_ENTITY_ID and SAML_IDP_CERT.
    name = "SAML_IDP_SSO_URL",
    type = (text = void),
  ),
  ( # Explicit IdP signing certificate in PEM or base64 DER form. Used only
    # in explicit mode. Public certificate only, never a private key.
    name = "SAML_IDP_CERT",
    type = (text = void),
  ),
  ( # The SP's entityID. Empty defaults to <BASE_URL>/saml/metadata, which is
    # also the metadata route. The ACS callback is <BASE_URL>/login/saml/callback.
    name = "SAML_SP_ENTITY_ID",
    type = (text = void),
  ),
  ( # Attribute carrying the stable subject identifier. Empty uses the
    # assertion's Subject NameID (transient NameIDs are rejected). The stored
    # credential's scoped id is always <IdP entityID>|<this value>.
    name = "SAML_NAMEID_ATTR",
    type = (text = void),
  ),
  ( # Attribute carrying the user's email address. A signed assertion's
    # address is authoritative for account linking (like a TLS LDAP bind).
    name = "SAML_EMAIL_ATTR",
    type = (text = void),
    default = (text = "email"),
  ),
  ( # Attribute carrying the user's display name.
    name = "SAML_DISPLAY_NAME_ATTR",
    type = (text = void),
    default = (text = "displayName"),
  ),
  ( # Attribute listing the user's groups (multi-valued). Values are matched
    # exactly against the shared group-to-role mapping table in /admin/ldap.
    name = "SAML_GROUPS_ATTR",
    type = (text = void),
    default = (text = "groups"),
  ),

  ( # Domain that inbound mail addresses are created under (M17-04). Empty
    # disables all inbound mail. A grain's address is <mailboxId>@<domain>,
    # where <mailboxId> is a random 22-character base64url token.
    name = "INBOUND_MAIL_DOMAIN",
    type = (text = void),
    default = (text = ""),
  ),
  ( # Enable inbound mail (M17-04). Defaults to false unless
    # INBOUND_MAIL_DOMAIN is set (then an unset value means enabled); an
    # explicit false keeps inbound mail off even when a domain is configured.
    name = "INBOUND_EMAIL_ENABLED",
    type = (bool = void),
    default = (bool = false),
  ),
  ( # Maximum number of stored messages per mailbox (M17-04). Older messages
    # are evicted first when the limit is exceeded.
    name = "INBOUND_EMAIL_MAX_MESSAGES",
    type = (text = void),
    default = (text = "1000"),
  ),
  ( # Maximum stored message bytes per mailbox (M17-04; default 500 MiB).
    # Older messages are evicted first when the limit is exceeded.
    name = "INBOUND_EMAIL_MAX_BYTES",
    type = (text = void),
    default = (text = "536870912"),
  ),
  ( # Address and port the inbound SMTP listener binds (M17-05). Loopback by
    # default; binding a non-loopback address logs a warning because Tempest
    # does not perform SPF/DKIM/DMARC checks (put a filtering MTA in front).
    name = "INBOUND_SMTP_LISTEN",
    type = (text = void),
    default = (text = "127.0.0.1:2525"),
  ),
  ( # Optional PEM certificate and key enabling STARTTLS on the inbound SMTP
    # listener (M17-05). Both must be set; inbound mail needs no AUTH and
    # refuses plaintext authentication either way.
    name = "INBOUND_SMTP_TLS_CERT_FILE",
    type = (text = void),
    default = (text = ""),
  ),
  ( # PEM private key matching INBOUND_SMTP_TLS_CERT_FILE (M17-05).
    name = "INBOUND_SMTP_TLS_KEY_FILE",
    type = (text = void),
    default = (text = ""),
  ),

  ( # Enable server-to-server grain transfers (M17-08). When false, outgoing
    # token creation and incoming pulls are refused. Read live.
    name = "TRANSFERS_ENABLED",
    type = (bool = void),
    default = (bool = true),
  ),
  ( # Allow grain transfers to contact private addresses (RFC 1918 and IPv6
    # unique-local, fc00::/7). Off by default and separate from
    # ALLOW_PRIVATE_NETWORK; loopback, link-local, multicast, unspecified,
    # the limited broadcast address and the server's own addresses are
    # always refused. Read live.
    name = "TRANSFERS_ALLOW_PRIVATE",
    type = (bool = void),
    default = (bool = false),
  ),
  ( # Maximum size in bytes of one transferred grain backup (M17-08).
    # Default is 2 GiB. Read live; an invalid value falls back to the default
    # with a warning.
    name = "TRANSFERS_MAX_BYTES",
    type = (text = void),
    default = (text = "2147483648"),
  ),
  ( # Maximum number of concurrent incoming transfers per account (M17-08).
    # Default is 1. Read live; an invalid value falls back to the default.
    name = "TRANSFERS_MAX_ACTIVE",
    type = (text = void),
    default = (text = "1"),
  ),
  ( # Optional comma-separated allowlist of transfer peer hosts (host or
    # host:port, case-insensitive). Empty allows any host the SSRF policy
    # permits. Applies to incoming sources and outgoing destinations.
    name = "TRANSFERS_ALLOWED_HOSTS",
    type = (text = void),
    default = (text = ""),
  ),

  ( # Suspend idle grains and release their resources, waking them on the
    # next request (M17-10). Read live by the standby sweep.
    name = "GRAIN_STANDBY_ENABLED",
    type = (bool = void),
    default = (bool = true),
  ),
  ( # Idle duration before a grain is suspended, as a Go duration string
    # (e.g. "30m"). Bounded to 1m..24h. A per-grain override on the grain
    # wins. Read live by the standby sweep.
    name = "GRAIN_STANDBY_TIMEOUT",
    type = (text = void),
    default = (text = "30m"),
  ),

  ( # Accept legacy WebKey API token delivery forms on token hosts (M17-19):
    # HTTP Basic with the token as the password, and the
    # /.sandstorm-token/<token>/<path> path prefix. Off by default. The root
    # host never accepts them and no query-string token is accepted. Read
    # live on every token-host request.
    name = "API_TOKEN_LEGACY_AUTH",
    type = (bool = void),
    default = (bool = false),
  ),

  ( # Default release channel for the update commands (M17-26): "stable" or
    # "beta". Resolution order is --channel, TEMPEST_UPDATE_CHANNEL, this
    # setting (environment file or database), the build-time default channel,
    # then "stable". Any other value is a configuration error.
    name = "UPDATE_CHANNEL",
    type = (text = void),
    default = (text = "stable"),
  ),
  ( # Default signed release manifest URL for check-update/update (M17-26).
    # Empty means none is configured, so the first check requires
    # --manifest-url (or TEMPEST_MANIFEST_URL). A "{channel}" placeholder is
    # replaced with the resolved channel. Resolution order is --manifest-url,
    # TEMPEST_MANIFEST_URL, this setting (environment file or database), then
    # the build-time pinned URL. No URL is baked into the build by default.
    name = "UPDATE_MANIFEST_URL",
    type = (text = void),
    default = (text = ""),
  ),
];
