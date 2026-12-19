# Offline mode

`OFFLINE_MODE=true` tells Tempest that the host has no outbound internet access.
It gates server-initiated network fetches, disables public ACME, and pairs with
local package installation. DNS and the wildcard record still have to be set up
on your local network.

## Enable it

```sh
OFFLINE_MODE=true
```

You can set it in `/etc/tempest/env` and restart, or in `/admin/settings` (the
server reads it per check; ACME is configured at startup, so changing it for
ACME requires a restart). The `tempest` CLI reads `OFFLINE_MODE` from the
process environment, then `/etc/tempest/env`, then the database setting.

## What it gates

- **Update checks and updates:** `tempest check-update` and `tempest update`
  refuse before resolving a manifest URL or making a request:

  ```
  tempest: check-update: offline mode is enabled; network access is disabled
  ```

  Exit status is 1. See [Upgrade](upgrade.md).
- **ACME:** if `OFFLINE_MODE` is on, automatic certificate acquisition is
  disabled unless `ACME_DIRECTORY_URL` points at a local ACME directory — a
  `localhost` host, a `.local` hostname, or a loopback / RFC 1918 IPv4 or IPv6
  private address. An existing stored certificate is still loaded and served.
  An environment variable / database setting that leaves the public Let's
  Encrypt URL in place therefore disables ACME with a logged warning.
- **App index and URL installs:** `APP_INDEX_URL` points at the app-index JSON
  document (`APP_INDEX_FORMAT=signed`, the default, requires an inline Ed25519
  signature verified with `APP_INDEX_PUBLIC_KEY`; `APP_INDEX_FORMAT=sandstorm-market`
  consumes the legacy unsigned Sandstorm App Market index such as
  `https://apps.sandstorm.org/apps/index.json`, with package and icon URLs
  derived from the index origin and each `.spk` still verified on install).
  With `OFFLINE_MODE=true` and no `APP_INDEX_MIRROR_DIR`, the server refuses to
  fetch it (the cached copy and the mirror are still served).
  The Market tab and install-by-URL flows are implemented; in offline mode
  `POST /account/apps/install-url` and `POST /admin/apps/install-url` refuse
  with 403, the admin URL form and the shell's Market install/update controls
  are hidden, and a cached list or mirror still serves. Local `.spk` upload and
  `tempest install-package` remain the install paths.

Offline mode does not disable DNS resolution, SMTP, OAuth, or the browser's own
access to the server; it only gates **server-initiated** outbound requests.

## Install apps locally

`tempest install-package FILE.spk` installs an `.spk` from a local file. With no
owner flag it installs globally (visible to every account); `--account ID`
installs privately for one account id and conflicts with `--global`.

```sh
tempest install-package test-app.spk
tempest install-package --account id_account base64url_file.spk
```

Additional flags for an uninstalled or test layout:

- `--global` — install for every account (the default);
- `--account ID` — install privately for this account id;
- `--sandstorm-dir DIR` — the server's data directory (default from the build's
  localstatedir);
- `--db PATH` — database path (default `<sandstorm-dir>/sandstorm.sqlite3`);
- `--packages-dir DIR` — apps directory (default `<sandstorm-dir>/apps`);
- `--temp-dir DIR` — unpack scratch directory (default
  `<localstatedir>/tmp/tempest`).

The command verifies the package with `spk.Unpack` and checks the manifest's
declared app API range against the server's supported version (see
[Packaging apps](develop/packaging.md)). It uses the database directly, so you
can run it when the service is stopped; start or restart the service afterwards
so the UI sees the package.

`--temp-dir` and `--packages-dir` may be on different filesystems. When the
final move would cross devices (for example, a tmpfs temp directory and a disk
apps directory), `install-package` copies the unpacked tree into the apps
directory and removes the scratch copy instead of failing with an
`invalid cross-device link` error. The server's web install path behaves the
same way.

## Mirroring an app index

`APP_INDEX_MIRROR_DIR` points at a local directory containing:

- `index.json` — the index document served by `APP_INDEX_URL`, in the format
  selected by `APP_INDEX_FORMAT`;
- `icons/<appId>.png`, `icons/<appId>.svg`, `icons/<appId>.jpg` (or `.jpeg`,
  `.webp`) — one icon per app in the index, with one of the supported
  extensions.

When it is set, the index and icons are read from the mirror instead of the
network, including in offline mode. In `signed` format the mirror index is
still verified with `APP_INDEX_PUBLIC_KEY`; in `sandstorm-market` format it is
parsed as the legacy unsigned index. Populate it with `rsync` from the index
host (the `index.json`, the icons directory, and any `.spk` packages you want
to serve). Offline mode refuses install-by-URL, so install packages locally
with `tempest install-package`, or upload the `.spk` file on the shell's Apps
page.

## Local DNS and TLS

Offline deployments still need local DNS names:

- `<BASE_URL host>` and `*.<BASE_URL host>` must resolve to the Tempest host
  (split-horizon DNS, `/etc/hosts` for a single machine, or a local resolver).
- Grain UIs use `ui-<grainID>.<BASE_URL host>`; without the wildcard record the
  root shell loads but grains fail to connect. The same wildcard also serves
  published sites at `<publicId>.<BASE_URL host>` (M6-02).
- Issue a certificate for `root,*.root` with `tempest cert self-signed` or point
  `ACME_DIRECTORY_URL` at a local ACME server (allowed by offline mode). See
  [TLS](tls.md).

If clients must trust a self-signed certificate, install the generated
`ca.pem` (the local CA, not the leaf `cert.pem`) into their trust store or use
a certificate from your local CA.
