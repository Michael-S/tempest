# Grain transfers

Tempest can move selected grains from one Tempest server to another with
short-lived, user-authorized bearer tokens. The transfer uses the
Sandstorm-compatible grain backup layout (`data/` plus stream-framed
metadata, see [Backup](backup.md)) as its wire format.

Owners start and follow transfers from the shell's **Transfers** page
(`#/transfers`); administrators configure the policy on `/admin/transfers`.
Every action is backed by the JSON endpoints under `/transfers/` described
below. Every endpoint is on the root host.

The Transfers page has an outgoing form (pick owned live grains or leave every
box unchecked for all, optionally record the destination URL, create a token
shown once with copy buttons, then cancel it), an incoming form (paste a
source URL and token, preview and select the remote grains, confirm that they
will be restored into your account, then follow per-grain progress and retry a
failed grain or cancel), and the incoming/outgoing history with per-grain
statuses and reasons. A token is only ever held in the creation response: the
history, detail and list responses never repeat it. The shell disables the
outgoing controls when `TRANSFERS_ENABLED` is false and the incoming controls
when transfers are disabled or `OFFLINE_MODE` is on.

## Protocol

An owner authorizes grains on the **source** server:

- `POST /transfers/outgoing` (session cookie + `X-Tempest-CSRF` header) with a
  JSON body `{ "destination": "https://peer.example", "grainIds": ["..."] }`.
  `destination` is optional and informational (validated against the URL rules
  and allowlist). `grainIds` is optional: omitted means every grain the caller
  owns and has not trashed. The response is
  `{ "id", "token", "listUrl", "backupUrl", "expiresAt" }`. The token is
  returned **once**; only its SHA-256 hash is stored, and it never appears in
  listings, logs, or audit details. Tokens expire after 24 hours (or earlier
  when cancelled).

The **destination** server (or any client holding the token) pulls the data
with `Authorization: Bearer <token>`:

- `GET /transfers/list` returns
  `{ "grains": [ { "id", "appId", "appVersion", "packageId", "title", "size", "lastUsed" } ] }`
  for the transfer's selected grains that are still owned by the token's
  account and not in the trash.
- `GET /transfers/backup/{grainId}` streams the grain as a Sandstorm-format
  `application/zip`. It stops the grain first and leaves it stopped, like the
  owner's own backup download.

These two bearer routes read only the `Authorization` header: a session
cookie (or any other credential) is never accepted, and every failure answers
an opaque 403. Tokens are compared by hash with constant-time handling.

The destination user starts an incoming pull (session cookie + CSRF header):

- `POST /transfers/incoming` with `{ "source": "https://peer.example", "token": "<64 hex chars>" }`
  fetches and returns `{ "grains": [...] }` as a preview. Nothing is stored.
- `POST /transfers/incoming` with the same fields plus
  `"grains": ["grain-id", ...]` creates an incoming transfer, returns 202 with
  the transfer record and per-grain `pending` rows, and starts the background
  download/restore.
- `GET /transfers` lists the caller's incoming and outgoing transfers newest
  first; `GET /transfers/{id}` returns one transfer with per-grain status
  (`pending`, `downloading`, `restoring`, `done`, `failed`, `cancelled`),
  reason and restored grain id. Both responses also carry the live policy
  fields (`enabled`, `offline`, `maxActive`, `allowPrivate`) at the top level
  so the shell can disable controls the server would refuse.
- `GET /transfers/outgoing/grains` lists `{ "grains": [...] }` from the
  caller's owned, not-trashed grains that `POST /transfers/outgoing` can
  authorize. A grain shared with the caller is never listed or exportable.
- `POST /transfers/incoming/{id}/retry` resets the failed grains of a finished
  incoming transfer back to `pending` (only `{"grainIds": [...]}` when given,
  otherwise every failed grain), reopens the transfer and relaunches the
  worker with the sealed remote token, so the token does not have to be pasted
  again. A completed or failed transfer can be retried; a cancelled or
  still-running one, a grain that has not failed, or a request from another
  account is refused (409/400/404), and the role, policy, allowlist, SSRF and
  concurrency checks apply exactly as for a new incoming transfer.
- `POST /transfers/incoming/{id}/cancel` cancels an incoming transfer
  (idempotent; stops an in-flight download and marks remaining grains
  cancelled). `POST /transfers/outgoing/{id}/cancel` cancels an outgoing
  token.

Each incoming grain is downloaded to a temporary file under the temp
directory (bounded by `TRANSFERS_MAX_BYTES`), validated as a Sandstorm-format
backup, checked against installed packages, and restored through the normal
restore path. A grain whose app is not installed on the destination is marked
`failed` with a clear reason; the app is never installed automatically and no
grain row or directory is created. A failure at any point removes the
temporary file and staging directory. Applying an expired, bad or cancelled
token fails closed.

Incoming transfers are persisted so their status survives a restart, and the
remote token is stored sealed under the session key (a database leak alone
does not yield a usable token). A running incoming transfer is **not** resumed
after a server restart: its worker is stopped on shutdown and the transfer
finishes as cancelled or failed. Finished transfer history is pruned after 7
days; outgoing tokens past their expiry are marked expired by the same
periodic purge.

## Reachability and prerequisites

Unlike mail, transfers need **no DNS record such as an MX record**. Each
server's root host (its `BASE_URL` host) must simply be reachable from the
other server:

- The source server must accept inbound HTTPS on its root host from the
  destination's address (open the firewall/NAT, or put both behind a reverse
  proxy that exposes the root host).
- The destination server must be able to make outbound HTTPS connections to
  the source's root host (and any peer named in `TRANSFERS_ALLOWED_HOSTS`).
- HTTPS is required outside localhost. A source URL with a path, query,
  fragment or credentials is rejected; only the scheme and host are accepted.
- Both servers need **compatible app packages installed** for the transferred
  grains. A grain whose app id is missing on the destination is refused per
  grain; the rest of the transfer continues. The app version on the
  destination must be at least the backup's version.
- Transfers **do not import sharing**: grants, share links and API tokens are
  not part of the backup format. The destination user becomes the sole owner
  of each restored grain.
- Inbound mail addresses and other server-local state are not transferred.

## Policy and limits

All settings are live-editable (no restart) and documented in
[Configure](configure.md):

| Setting | Default | Meaning |
|---|---|---|
| `TRANSFERS_ENABLED` | `true` | Master switch for outgoing token creation and incoming pulls (Bearer pull routes also refuse when false). |
| `TRANSFERS_ALLOW_PRIVATE` | `false` | Allow peers on RFC 1918 / IPv6 unique-local addresses. Separate from `ALLOW_PRIVATE_NETWORK`; loopback, link-local (including metadata endpoints), multicast, unspecified, broadcast and the server's own addresses are always refused. |
| `TRANSFERS_MAX_BYTES` | `2147483648` | Maximum size of one downloaded grain backup (2 GiB default). |
| `TRANSFERS_MAX_ACTIVE` | `1` | Maximum concurrent incoming transfers per account. Further requests answer 429. |
| `TRANSFERS_ALLOWED_HOSTS` | empty | Optional comma-separated allowlist of peer hosts (`host` or `host:port`, case-insensitive) for incoming sources and outgoing destinations. Empty allows any host the SSRF policy permits. |

Every address a peer hostname resolves to is checked against the transfer
SSRF policy before any connection, and the download connection is pinned to
the checked address (a second DNS answer cannot redirect it). Redirects from
peer servers are refused, and peer cookies are never sent. `OFFLINE_MODE`
disables incoming transfers (they are server-initiated outbound fetches);
outgoing authorization still works because it fetches nothing.

There is no account-level storage quota in Tempest: the per-transfer byte cap
(`TRANSFERS_MAX_BYTES`) and the per-account concurrency cap
(`TRANSFERS_MAX_ACTIVE`) are the enforced limits, and restored grains get the
normal per-grain disk quota (`DISK_QUOTA_BYTES`).

Audit actions (no token values, only transfer ids, grain ids and host names):
`transfer.outgoing.create`, `transfer.incoming.create`, `transfer.backup`,
`transfer.retry`, `transfer.cancel`, `transfer.complete`, and
`transfer.policy` (one row per changed `TRANSFERS_*` setting from
`/admin/transfers`).

## Admin policy page

`/admin/transfers` mirrors `/admin/mail`: one form edits
`TRANSFERS_ENABLED`, `TRANSFERS_ALLOW_PRIVATE`, `TRANSFERS_MAX_BYTES`,
`TRANSFERS_MAX_ACTIVE` and `TRANSFERS_ALLOWED_HOSTS` (all live, no restart; a
blank cap restores the schema default), and the page shows the server-wide
active counts (outgoing tokens still active and unexpired, incoming transfers
pending or running) plus the 20 newest failed per-grain rows and failed
transfers with their reasons. It never shows a token, token hash or peer URL
credentials, and every changed setting writes one `transfer.policy` audit row.
