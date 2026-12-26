@0x9498f3818bafa387;
# This schema describes the APIs available from Sandstorm's externally
# facing websockets (as opposed to those available to grains).
#
# If your sandstorm server is sandstorm.example.net and has HTTPS enabled,
# you can connect to this API at the url:
#
#   wss://sandstorm.example.net/_capnp-api
#
# The bootstrap interface will be of type ExternalApi

using Go = import "/go.capnp";
$Go.package("external");
$Go.import("zenhack.net/go/tempest/capnp/external");

using Util = import "util.capnp";
using Collection = import "collection.capnp";
using Spk = import "package.capnp";
using Grain = import "grain.capnp";
using Identity = import "identity.capnp";
using Powerbox = import "powerbox.capnp";

interface ExternalApi {
  # The bootstrap interface when connecting to the externally facing
  # websocket

  getSessions @0 () -> Sessions;
  # Return handles to sessions for the current user. Fields representing
  # roles the user does not have will be left null. A caller with no
  # credential at all (no session cookie) is refused; a guest identity
  # (M2-05) is a real credential, so a not-logged-in visitor who opens a
  # share link gets a visitor session (visitor non-null, user null,
  # isAnonymous true). logged-in status is determined by
  # the HTTP headers used in the websocket connection request (A session
  # cookie for the web UI. TODO: we may want to support bearer tokens
  # or something for programmatic access?

  restore @1 (sturdyRef :Data) -> (cap :Capability);
  # Restore a sturdyRef as a live capability.

  authenticator @2 () -> (authenticator :Authenticator);
  # Return an authenticator that can be used to log in.

  events @3 (events :ServerEvents);
  # Subscribe to events the server pushes to this shell connection, by passing
  # a capability that implements ServerEvents. Today the only event is an offer
  # (M4-04b): an app called SessionContext.offer and the user should see a
  # dialog. The server holds its own reference to the passed capability until
  # the connection closes, so a reload ends the subscription; the new shell must
  # call events() again and fetch pendingOffers, because a push that happened
  # while no shell was subscribed cannot be replayed.
  #
  # The direction is caller-passes-capability rather than
  # `-> (events :ServerEvents)` because a capability returned to the caller
  # cannot also be called by the server: the push must travel over a capability
  # the shell owns.

  acceptOffer @4 (token :Text, action :Text) -> (viewId :Data);
  # Resolve an offer token pushed through ServerEvents.offer. `action` is one
  # of "add", "open", "save" or "dismiss". "add" and "open" attach the offered
  # view to the caller's keyring (like SessionContext.openView) and return its
  # keyring id in `viewId`; "save" persists the capability and returns an empty
  # id; "dismiss" releases it. The token is bound to the offering session's
  # account, grain and session, so a token presented by anyone else is
  # refused. A refusal for the wrong binding leaves the registration intact,
  # so a guessed token cannot cancel the offer its owner is still looking at;
  # any accepted or dismissed outcome releases the registration.

  beginPowerboxRequest @5 (cap :Capability, descriptor :Powerbox.PowerboxDescriptor,
                           grainId :Text) -> (token :Text);
  # Mint a single-use request token for the grain whose iframe initiated a
  # powerbox request (M4-04c). The shell has already picked `cap` from the
  # user's capabilities; `descriptor` is the query descriptor that matched it,
  # and `grainId` identifies the requesting grain. The token is bound to the
  # caller's account, that grain and the caller's session, expires after ten
  # minutes, and may be exchanged exactly once with
  # SessionContext.claimRequest on that grain's connection.

  pendingOffers @6 () -> (offers :List(OfferInfo));
  # The offers that are still waiting for this connection's answer, oldest
  # first. A shell calls this once per page load, right after events(): a push
  # that happened while the shell was reloading (or before it subscribed) is
  # not replayed, and the registration lives on the server for ten minutes, so
  # this is the only way to catch up. Only offers bound to the caller's
  # account and user session are listed; another tab's offers are not.

  dismissNotification @7 (id :Text);
  # Dismiss an ongoing notification the user was shown (M4-06b): the row is
  # removed and the grain's stay-awake handle released, so the app is told to
  # prepare for shutdown (grain.capnp puts the cancel before the release).
  # `id` comes from UserSession.ongoingNotifications. Ids belonging to another
  # account, or notifications that already ended, are ignored rather than
  # rejected: a stale id from a poll that crossed the app cancelling must not
  # turn a click into an error.

  beginNetworkCapabilityRequest @8 (grainId :Text, hosts :List(Text)) -> (token :Text);
  # Mint a single-use request token for an `IpNetwork` capability (M4-09b).
  #
  # The powerbox request path cannot deliver this capability the ordinary way:
  # `beginPowerboxRequest` carries the picked capability from the caller, and
  # the shell never holds a host-implemented `IpNetwork` to pass. The shell
  # therefore names the requesting grain and the hosts the user approved, and
  # the server serves the capability itself.
  #
  # `hosts` is the user-approved allowlist: DNS names and/or IP literals the
  # granted capability may reach. Every entry is checked against the server's
  # network policy (loopback, link-local, private ranges unless
  # ALLOW_PRIVATE_NETWORK is on, and the server's own addresses are refused),
  # so a user cannot approve a destination the policy forbids. An empty list is
  # refused: an unrestricted IpNetwork is never handed out.
  #
  # The token is bound to the caller's account, `grainId` and the caller's
  # session, expires after ten minutes, and may be exchanged exactly once with
  # SessionContext.claimRequest on that grain's connection, like any other
  # powerbox request token. The capability is not persistable.

  acceptOfferInto @9 (token :Text, action :Text, targetGrainId :Text) -> (viewId :Data);
  # Resolve an offer like acceptOffer @4, but for "add" and "save" attach the
  # offered view to the named target grain as a grain-owned sturdy reference
  # instead of the caller's account keyring (M17-13). `targetGrainId` must name
  # a live grain owned by the caller and different from the offering grain; a
  # non-empty target with "open" or "dismiss" is refused without consuming the
  # offer. A successful target attachment returns an empty `viewId`. An empty
  # `targetGrainId` behaves exactly like acceptOffer @4.
}

interface ServerEvents {
  # Events pushed from the server to one shell connection (M4-04b).

  offer @0 (offer :OfferInfo);
  # An app offered a capability to the user. The shell shows the offer dialog;
  # the user's choice is sent back with ExternalApi.acceptOffer using the same
  # token.
}

struct OfferInfo {
  token @0 :Text;
  # The bearer token for ExternalApi.acceptOffer. Never shown to the user and
  # never logged.

  title @1 :Util.LocalizedText;
  # Short noun phrase naming the offered object.

  verbPhrase @2 :Util.LocalizedText;
  # What holding the capability lets the user do, e.g. "can edit".

  description @3 :Util.LocalizedText;
  # Longer description, suitable for a tooltip.

  tags @4 :List(Powerbox.PowerboxDescriptor.Tag);
  # The offered descriptor's tags, so the shell can render and match the offer
  # without decoding a packed descriptor again.

  grainId @5 :Text;
  # The grain whose SessionContext made the offer, i.e. what "open" should
  # open. It is also the grain an accepted view is attached under. Empty in a
  # malformed offer; the shell then shows no "open" action.

  kind @6 :Text;
  # The offering source kind ("provider-grain" for a grain's own offer;
  # M17-12). Mirrors the shell-bridge candidate kinds.

  providerId @7 :Text;
  # The offering source's provider id ("grain:<id>"); never a capability id.

  quality @8 :Text;
  # The offer descriptor's match quality name ("preferred", "acceptable",
  # "unacceptable" or the enum name of a future value).
}

struct Sessions {
  visitor @0 :VisitorSession;
  user @1 :UserSession;
  isAdmin @2 :Bool;
  # True when the account's role encompasses admin. The shell uses it to
  # show admin-only controls (e.g. installing a package for everyone). It is
  # a convenience for presentation only; the server re-checks the role on
  # every privileged operation.

  isAnonymous @3 :Bool;
  # True when the caller is browsing with a guest identity the server minted
  # on this connection (M2-05). Guests get a visitor session so shared grains
  # open without a login prompt; the shell shows a banner and hides the
  # account-only pages, which require the user role.

  admin @4 :AdminSession;
  # Present only when the account's role encompasses admin (M3-09). It is a
  # separate capability, not a flag: user-facing APIs carry no admin
  # operations, so a user session cannot perform one even if the shell is
  # tricked. The capability is per-connection; the server re-checks the role
  # on every admin call, so a demotion takes effect on the caller's next
  # request (their existing connection keeps working until they reload).

  demoBannerText @5 :Text;
  # Demo mode banner text (M5-07), from DEMO_BANNER_TEXT. Empty when demo
  # mode is off or no banner text is configured.

  demoResetInterval @6 :Text;
  # Human-readable reset interval for the demo-mode notice, e.g. "24 hours".
  # Empty when demo mode is off. The shell shows "This instance resets every
  # <interval>" when this is non-empty.

  offlineMode @7 :Bool;
  # True when OFFLINE_MODE is on (M5-07/M6-01b). Server-initiated fetches,
  # including install-by-URL, are disabled; the shell hides URL-install
  # controls and leaves .spk uploads as the install path.

  locale @8 :Text;
  # The server-negotiated locale tag for the shell's translation catalog
  # (M7-03a): the lang cookie override, else the Accept-Language best match,
  # else "en". Always a shipped catalog tag.
}

interface AdminSession {
  # An AdminSession provides operations that require the 'admin' role. It is
  # handed out by ExternalApi.getSessions only to admins, and every method
  # re-checks the caller's role in the database, so a forged client is
  # refused too. Each mutation mirrors the server-rendered /admin panel and
  # writes the same audit row through the same helper.

  users @0 (into :Collection.Pusher(Text, AccountInfo));
  # Push the full account listing, keyed by account id. Unlike
  # UserSession.findAccounts this exposes every account, and fills
  # AccountInfo.role and AccountInfo.disabled.

  setRole @1 (accountId :Text, role :Text);
  # Change an account's role. Only "visitor", "user" and "admin" are
  # accepted. An admin may not change their own role (self-demotion could
  # lock the last admin out); the call fails with a permission error.

  disable @2 (accountId :Text, disabled :Bool);
  # Disable or re-enable an account. Disabling revokes every session the
  # account has; the change is effective immediately. An admin may not
  # disable their own account.

  deleteUser @3 (accountId :Text, deleteGrains :Bool);
  # Delete an account. When the account owns grains, deleteGrains selects
  # what happens to them first: true purges the grains and their data,
  # false transfers them to the calling admin's keyring. An admin may not
  # delete their own account.

  stats @4 () -> (users :UInt32, grains :UInt32, packages :UInt32, diskBytes :UInt64);
  # Server-wide counters: accounts, grains (live and trashed), installed
  # packages, and the bytes used by the grain and package data directories.
}

interface Authenticator {
  # An authenticator provides functionality for authenticating a user with
  # the Tempest server.

  sendEmailAuthToken @0 (address :Text);
  # Send an email authentication token to the specified email address.
  # Making an http request to /login/email/<base64url-encoded token> will
  # return a response that sets a login cookie. In the future, it will
  # be possible to also redeem the token via ExternalApi.restore(), returning
  # some appropriate capability.
}

interface VisitorSession {
  # A VisitorSession provides operations that only require the 'visitor' role.

  views @0 () -> (views :UiView.Keyring);
  # Get the ui views into grains that the caller has access to. The keys are
  # opaque base64-url encoded identifiers. These are stable for a given user,
  # but references to the same view held by different users may not have the
  # same key.
  #
  # In the case where the view is the root UiView of a grain, the key is the
  # same as the grain id.
  #
  # Only live grains are included; trashed grains are returned by
  # trashedViews.

  trashedViews @1 () -> (views :UiView.Keyring);
  # Get the ui views into grains in the caller's keyring that are in the
  # trash and can still be restored. The keys are as in views(). A grain
  # appears in exactly one of views() and trashedViews(): moving a grain to
  # the trash removes it from the former and adds it to the latter.
}

struct Package {
  manifest @0 :Spk.Manifest;
  controller @1 :Controller;
  appId @2 :Text;
  # The package's app id (the signing key, in Sandstorm's base32 form).
  # Empty for legacy packages installed before M1-06, whose app id is
  # unknown. The shell groups installed versions by this value; it must not
  # be used as a filesystem path.

  interface Controller {
    create @0 (title :Text, actionIndex :UInt32) -> (id :Text, view :UiView);
    # Create a new grain using this package, with the given title
    # and using the action at the specified index in manifest.Actions
    # to spawn. Right now the action must have input == none.
    # Returns the id of the new grain and it's primary UiView.
  }

  interface InstallStream extends (Util.ByteStream) {
    # An InstallStream is a Util.ByteStream into which an .spk file can
    # be written; when done() is called, the package will be installed
    # and become available to the user.

    getPackage @0 () -> (id :Text, package :Package);
    # getPackage returns the package once it is installed. Generally,
    # users will want to call this immediately, and then write the
    # spk using write. This will not return until after done() is called.
  }
}

interface UserSession {
  # A UserSession provides operations that require the 'user' role.

  installPackage @0 (global :Bool) -> (stream :Package.InstallStream);
  # Install a package. If the stream is dropped before calling done(), installation
  # is cancelled. `global` requests a server-wide install visible to every
  # account; it requires the admin role. Without it the package is owned by the
  # caller and visible only to them after installation.

  listPackages @1 (into :Collection.Pusher(Text, Package));
  # List the packages that the caller has installed.

  uninstallPackage @2 (id :Text) -> (ok :Bool, reason :Text);
  # Uninstall an app. The package must be visible to the caller: a package
  # they installed, or a global package (which only an admin may uninstall).
  # The uninstall is refused while any grain still uses the package; reason
  # then names how many grains are in the way. Grains are never deleted as a
  # side effect: trash and permanently delete them first.

  listSharingTokens @3 () -> (grains :List(GrainSharingLinks));
  # List the caller's outstanding sharing links, grouped by grain. Only
  # grains the caller owns are included (sharing links are an owner-only
  # surface), and only groups with at least one live link: expired tokens and
  # grains without links are omitted. Within a group the links are newest
  # first.
  #
  # The token strings themselves are not stored (only their hashes), so this
  # listing identifies each link by its hash and cannot reproduce the URL.

  findAccounts @4 (query :Text) -> (accounts :List(AccountInfo));
  # Find accounts to share a grain with (M2-04's named grants). `query` is
  # matched case-insensitively three ways: exactly against a verified email
  # address or preferred handle, and - only for callers with role user or
  # higher - as a prefix of a display name or handle. At most ten accounts are
  # returned.
  #
  # Privacy: an account's email is filled in only for admins, or when it is
  # the exact address searched for. Other matches carry an empty email, so the
  # lookup cannot be used to harvest addresses.

  # Ordinals here must be contiguous. M2-05's planned convertAnonymous could
  # not keep @5 reserved: capnp rejects a hole, so if account conversion ever
  # lands it appends a new ordinal after markActivityRead rather than reusing
  # one.

  activity @5 (since :UInt64) -> (events :List(ActivityInfo), next :UInt64);
  # List the caller's activity feed, newest first (M4-06a). The shell polls
  # this every 30 seconds; websockets would be nicer but have no protocol
  # here.
  #
  # `since` is the `next` value returned by the previous call, or 0 on the
  # first load. 0 returns the newest events (up to a server-chosen limit);
  # a later call passes the previous `next` and receives only newer events,
  # so the feed and the badge stay cheap. `next` is the largest event id in
  # the result, or `since` when nothing is new.
  #
  # Visibility is re-checked on every call: events whose grain was trashed or
  # deleted, or whose grant the caller lost, are not returned. Only an
  # account with the user role is handed this interface, so guests can never
  # read a feed.

  unreadCount @6 () -> (count :UInt32);
  # The number of the caller's unread events that it can still see, using the
  # same visibility filter as activity(). A revoked recipient's badge drops
  # with its rows.

  markActivityRead @7 (ids :List(UInt64)) -> (unread :UInt32);
  # Mark events read for the caller. Ids that belong to another account, or
  # that are already read, are ignored rather than rejected: the shell sends
  # the id of the item the user opened, and a stale id must not turn a click
  # into an error. `unread` is the caller's remaining unread count, so the
  # badge updates without a second call.

  ongoingNotifications @8 () -> (notifications :List(OngoingNotificationInfo));
  # The caller's live ongoing notifications (M4-06b), oldest first: what the
  # shell's notification strip shows. An ongoing notification is what an app
  # registered through stayAwake (e.g. "recording"); it stays listed until the
  # owner dismisses it with ExternalApi.dismissNotification, the app cancels
  # it, the app drops its handle, or the 24-hour safety expiry fires. Rows do
  # not survive a server restart: the app re-registers by calling stayAwake
  # again. The shell polls this alongside activity(); a notification whose
  # grain was trashed or deleted is omitted.
}

struct OngoingNotificationInfo {
  # One live ongoing notification, as returned by
  # UserSession.ongoingNotifications (M4-06b). Everything here is plain data:
  # the capability the app handed to stayAwake stays on the server, because a
  # notification is not persistent by design (R6).

  id @0 :Text;
  # The dismiss handle ExternalApi.dismissNotification takes.

  grainId @1 :Text;
  # The grain whose app registered the notification; the shell links to it.

  grainTitle @2 :Text;

  caption @3 :Text;
  # The app-provided plain-text caption (e.g. "recording").

  created @4 :UInt64;
  # Unix timestamp (seconds) at which the notification was registered.
}

struct AccountInfo {
  # One account returned by UserSession.findAccounts.

  id @0 :Text;
  # The account id, which is what addGrant takes.

  displayName @1 :Text;

  handle @2 :Text;
  # Preferred handle; empty when the account has not picked one.

  email @3 :Text;
  # A verified email address, subject to the privacy rule above: empty unless
  # the caller is an admin or `query` was this exact address.

  role @4 :Text;
  disabled @5 :Bool;
  # The account's role and disabled state. They are filled only by
  # AdminSession.users; UserSession.findAccounts leaves them at their
  # defaults, because a share dialog has no use for them (M3-09).
}

struct GrantInfo {
  # One named grant on a grain, as returned by UiView.Controller.listGrants.

  accountId @0 :Text;
  # The grantee's account id.

  displayName @1 :Text;

  handle @2 :Text;

  permissions @3 :Identity.PermissionSet;
  # The permission set this grant carries, indexed as in
  # UiView.ViewInfo.permissions. Its length is the length the grant was made
  # with, which may differ from the app's current list after an upgrade.

  note @4 :Text;

  created @5 :UInt64;
  # Unix timestamp (seconds) at which the grant was created; 0 if unknown.

  grantorId @6 :Text;
  # The account that made this grant. Only that grantor (or an account
  # removing it through removeGrant) may revoke it; another grantor's grant on
  # the same grain is independent.
}

struct ActivityInfo {
  # One event in the caller's activity feed, as returned by
  # UserSession.activity (M4-06a).

  id @0 :UInt64;
  # The row id. It is the cursor for `since` and what markActivityRead takes.
  # It is not a secret and is meaningless outside the caller's own feed.

  grainId @1 :Text;
  # The grain the event belongs to; the shell links to grain/<id><path>.

  grainTitle @2 :Text;
  # The grain's title at read time, so a row renders without a keyring sync.

  path @3 :Text;
  # The location within the grain (ActivityEvent.path): no leading '/', and
  # empty means the grain root.

  threadPath @4 :Text;
  # The thread the event belongs to; empty when it has none.

  typeId @5 :UInt16;
  # The app's event type (ActivityEvent.type).

  title @6 :Text;
  # The display title, derived on write from the notification caption, the
  # thread title, or the app's verb phrase for typeId.

  body @7 :Text;
  # Extended text; the schema event has no body yet, so this is empty.

  created @8 :UInt64;
  # Unix timestamp (seconds) at which the event was recorded.

  read @9 :Bool;
  # True once the caller opened the event.
}

struct GrainSharingLinks {
  # One grain's outstanding sharing links, as returned by
  # UserSession.listSharingTokens. A group appears only when it has at least
  # one live link.

  grainId @0 :Text;
  # The grain the links point at.

  grainTitle @1 :Text;
  # The grain's title, so the shell can label the group without a keyring
  # sync.

  tokens @2 :List(SharingTokenInfo);
  # The grain's live links, newest first.
}

struct UiView {
  # A UiView includes information about and access to a Grain.UiView. For now,
  # this maps 1-to-1 onto grains, but in the future Tempest will support
  # interfacing with any implementation of the UiView interface, which will
  # enable for example exporting multiple UiViews from the same grain.

  title @1 :Text;
  # The title of the view

  sessionToken @2 :Text;
  # A session token which can be exchanged for a cookie on a ui-* subdomain. To
  # open a UI session in the browser, navigate to:
  #
  #   http(s)://ui-${subdomain}.sandstorm.example.net/_sandstorm-init?sandstorm-sid=${sessionToken}&path=${path}
  #
  # This will set an authentication cookie using the Set-Cookie header, and
  # return a redirect to /${path}
  #
  # The token is valid until `handle` is dropped.

  subdomain @3 :Text;
  # The the subdomain, sans ui- prefix, that a session for this grain view
  # should be loaded from.

  viewInfo @4 :Grain.UiView.ViewInfo;
  # View info for the UiView.

  appVersion @5 :UInt32;
  # The app version this grain currently runs, copied from its package. 0 for
  # grains whose package predates version tracking.

  updateAvailable @6 :Bool;
  # True when a newer version of the same app (same appId) is installed and
  # visible to the caller. The shell shows the update control only when this
  # is set.

  updateAppVersion @7 :UInt32;
  # The version of that newer package. Meaningful only when updateAvailable is
  # true.

  updateUpgradable @8 :Bool;
  # Whether the newer package can upgrade from appVersion (its
  # minUpgradableAppVersion is <= appVersion). When false, the shell says the
  # grain cannot be updated from appVersion to updateAppVersion instead of
  # offering the button.

  viewInfoKnown @9 :Bool;
  # True when viewInfo was copied from the grain's cached ViewInfo. An empty
  # viewInfo.permissions with this false means the grain has never been opened,
  # so the app's permissions are unknown (the shell says "open the grain once");
  # with this true it means the app genuinely declares no permissions, and a
  # link's recipients get full access.

  controller @0 :Controller;
  # Controller for manipulating the grain. When controller is dropped, sessionToken
  # is invalidated.

  interface Controller {
    makeSharingToken @0 (permissions :Identity.PermissionSet, note :Text,
                         expiresInSeconds :UInt32) -> (token :Text);
    # Make a sharing token, which can be used to construct sharing URLs. The url should be:
    # http(s)://sandstorm.example.net/#/shared/${token}
    #
    # The permissions argument specifies which permissions should be shared. Each index
    # corresponds to a permission from the permissions field of the ViewInfo.
    #
    # Note is a human-readable note regarding the token; this may be displayed in various
    # places in the UI.
    #
    # expiresInSeconds is the lifetime of the token, in seconds; 0 means it never
    # expires.
    #
    # In addition to accessing the UiView from the UI, you can also pass it to
    # ExternalApi.restore, which will return a Util.Getter(Util.KeyValue(Text, UiView)),
    # where the key is as in the collection returned by VisitorSession.view().

    listSharingTokens @1 () -> (tokens :List(SharingTokenInfo));
    # List the outstanding sharing tokens for this grain, newest first. The
    # token string itself is not stored (only its hash), so entries identify
    # themselves by the hash in SharingTokenInfo.id; the URL cannot be shown
    # again. Requires the caller to own the grain.

    revokeSharingToken @2 (id :Data);
    # Revoke the token whose hash is id, as returned by listSharingTokens.
    # Idempotent. Requires the caller to own the grain. This stops new
    # redemptions; it does not remove grants already redeemed from the token.

    rename @3 (title :Text);
    # Rename the grain. The title is trimmed of leading and trailing
    # whitespace, and must be non-empty and at most 255 bytes. Requires the
    # caller to own the grain or hold the admin role.
    #
    # The rename does not restart the grain's container; it takes effect in
    # every UI after the owner's keyring is next synced.

    trash @4 ();
    # Move the grain to the trash: it disappears from the keyring and its
    # container stops. The data is kept, and restore() returns the grain to
    # the keyring. Idempotent. Requires the caller to own the grain or hold
    # the admin role.

    restore @5 ();
    # Restore the grain from the trash, returning it to the keyring. The next
    # request starts the container again. Idempotent. Requires the caller to
    # own the grain or hold the admin role.

    deletePermanently @6 ();
    # Delete the grain and all of its data forever: the container is stopped,
    # the grain's directory is removed, and its keyring entries, sturdyRefs and
    # row are deleted. Intended for a grain that is already in the trash; the
    # shell only offers it there. Not reversible. Requires the caller to own
    # the grain or hold the admin role. Trashed grains older than 30 days are
    # deleted by a background job regardless.

    restart @7 ();
    # Restart the grain's app: its container is stopped and its cached
    # sessions are dropped, so the next request starts a fresh container and
    # session. In-flight requests fail cleanly. The grain's data and directory
    # are untouched. Returns once the old process has actually exited, so a
    # subsequent request cannot race it for the sandbox directory. Restarting
    # a trashed grain fails instead of starting one. Requires the caller to
    # own the grain or hold the admin role.

    getDebugLog @8 (sinceSeq :UInt64) -> (lines :List(LogLine), nextSeq :UInt64);
    # Read the tail of the grain's in-memory debug log: the app's stdout and
    # stderr plus the sandbox launcher's own startup failures, captured while
    # the app runs. Only the most recent output is retained; a restart
    # preserves the log, so the crash that preceded a restart is still
    # visible afterwards.
    #
    # Returns the retained lines whose seq is greater than sinceSeq, oldest
    # first, and the seq the next line will get. Poll with the previous
    # nextSeq to receive only new lines. Reading does not consume the log.
    # Requires the caller to own the grain or hold the admin role; app output
    # is not filtered, so it may contain anything the app chose to print.

    updateApp @9 () -> (ok :Bool, message :Text);
    # Update the grain to the newest installed version of its app that the
    # caller can see, keeping the grain's data. The server stops the app,
    # writes a backup of the grain under the server's backups directory, and
    # then switches the grain's package; the next request starts the new
    # version.
    #
    # ok is false when the update was refused, with message explaining why:
    # the caller is not the owner or an admin (also thrown), the grain is
    # trashed (also thrown), the app has no recorded identity (legacy
    # import), or the new version's minUpgradableAppVersion is above the
    # grain's current version. When the grain already runs the newest visible
    # version, ok is true with a message saying so and nothing changes.
    # Requires the caller to own the grain or hold the admin role.

    addGrant @10 (grantee :Text, permissions :Identity.PermissionSet, note :Text);
    # Grant the account `grantee` (an account id from findAccounts) the given
    # permissions on this grain, recording the caller as the grantor. Access
    # is the union of every grant on the grain (named grants and redeemed
    # links). The account must already exist; no account is created as a side
    # effect. Requires the caller to own the grain or hold the admin role. A
    # grantee cannot re-grant; broader re-sharing policy is M2-05's.

    listGrants @11 () -> (grants :List(GrantInfo));
    # List the named grants on this grain, in creation order. Requires the
    # caller to own the grain or hold the admin role.

    removeGrant @12 (grantee :Text);
    # Remove the caller's own grant to `grantee` on this grain. Other
    # grantors' grants are untouched, so two grantors can revoke
    # independently. Takes effect on the grantee's next request, which
    # re-resolves permissions. Idempotent. Requires the caller to own the
    # grain or hold the admin role.

    getUsage @13 () -> (usage :GrainUsage);
    # Read the grain's live cgroup v2 resource usage and effective limits
    # (M6-05a): memory.current/memory.max, cpu.stat usage_usec and cpu.max,
    # and pids.current/pids.max; plus the optional memory details (M9-02):
    # memory.peak, the memory.stat breakdown (anon, file, kernel, slab, sock,
    # shmem), the running memory.events counters (high, max, oom, oom_kill)
    # and the sample time. The shell polls this for the focused grain. When
    # cgroup v2 is unavailable (or the grain's container is not running)
    # available is false and the limit fields carry the effective configured
    # limits while the usage counters and the memory details are zero.
    # Requires the caller to own the grain or hold the admin role, like
    # getDebugLog.

    listCapabilities @14 () -> (offered :List(OfferedCapability), saved :List(SavedCapabilityInfo));
    # List the capabilities this grain offers and the capabilities it has
    # saved (M8-02), for the grain settings page. `offered` decodes the
    # matchRequests in the grain's cached ViewInfo, omitting descriptors marked
    # "unacceptable" and marking tag payloads that cannot be decoded as
    # unreadable. `saved` lists the sturdyRefs the grain saved through
    # SandstormApi.save, classified by kind; it carries only an 8-byte hash
    # prefix, never the bearer token. Requires the caller to own the grain or
    # hold the admin role, like getDebugLog.

    revokeCapability @15 (tokenHashPrefix :Data) -> (ok :Bool, message :Text);
    # Revoke one saved capability from the grain, named by the 8-byte hash
    # prefix returned in SavedCapabilityInfo.tokenHashPrefix. Deletes the
    # grain's own sturdyRefs row (leaving every user's keyring view and every
    # other grain's rows untouched), calls MainView.drop only when no
    # reference to the object remains, writes a capability.revoke audit row,
    # and never deletes the app's object or its data. Ambiguous prefixes are
    # refused (ok is false) rather than revoking the wrong row; a prefix that
    # matches nothing returns ok true with a message saying the capability was
    # already gone. Requires the caller to own the grain or hold the admin
    # role; a trashed grain is refused like other writes.
  }

  interface Keyring extends (Collection.Puller(Text, UiView)) {
    # A Keyring represents the set of capabilities (always UiViews) which
    # belong directly to the user (as opposed to e.g. ones that are held by
    # grains). These are displayed in the user's grain list in the UI.

    attach @0 (controller :Controller);
    # Add a UiView to the keyring.
  }
}

struct LogLine {
  # One line of a grain's debug log, as returned by
  # UiView.Controller.getDebugLog.

  seq @0 :UInt64;
  # Assigned by the server and strictly increasing per grain. Pass it back
  # as sinceSeq to read only newer lines.

  stream @1 :Text;
  # "stdout" or "stderr".

  time @2 :UInt64;
  # Unix time in milliseconds at which the line was complete (0 if the
  # server did not record one). Milliseconds rather than seconds so that
  # ordering within a second is visible.

  text @3 :Text;
  # The line, without its trailing newline. A line longer than 8 KiB is
  # split into consecutive lines of at most 8 KiB.
}

struct SharingTokenInfo {
  # An outstanding sharing token, as returned by UiView.Controller.listSharingTokens.

  id @0 :Data;
  # sha256 hash of the token. The token itself is not stored, so this is the
  # only handle for the link; it cannot be turned back into a URL.

  note @1 :Text;
  # The note supplied when the token was created.

  permissions @2 :Identity.PermissionSet;
  # The permissions the token grants, indexed as in UiView.ViewInfo.permissions.
  # The length is the length the token was created with, which may differ from
  # the app's current list after an upgrade.

  created @3 :UInt64;
  # Unix timestamp (seconds) at which the token was created; 0 if unknown
  # (rows that predate the column, or imported data).
}

struct GrainUsage {
  # Live cgroup v2 resource usage and limits of one grain (M6-05a) plus disk
  # usage and limit (M6-05b), as returned by UiView.Controller.getUsage.

  available @0 :Bool;
  # True when the grain's cgroup directory exists (cgroup v2 is available and
  # the container has been started). When false the counters are zero and
  # the limit fields carry the effective configured limits.

  memoryCurrent @1 :UInt64;
  # memory.current in bytes.

  memoryMax @2 :UInt64;
  # memory.max in bytes; 0 means unlimited ("max").

  cpuUsageUsec @3 :UInt64;
  # cpu.stat usage_usec: total CPU time consumed in microseconds.

  cpuMaxQuota @4 :UInt64;
  # cpu.max quota in microseconds per period; 0 means unlimited.

  cpuMaxPeriod @5 :UInt64;
  # cpu.max period in microseconds (0 when cpu.max is "max").

  pidsCurrent @6 :UInt64;
  # pids.current: tasks currently in the grain's cgroup.

  pidsMax @7 :UInt64;
  # pids.max; 0 means unlimited ("max").

  diskUsedBytes @8 :UInt64;
  # Measured size of the grain's sandbox in bytes, from the periodic size
  # check (M6-05b). Zero until the first measurement.

  diskQuotaBytes @9 :UInt64;
  # Effective disk quota in bytes; 0 means unlimited ("max").

  diskOverQuota @10 :Bool;
  # True when the last measured disk usage is at or above the quota. New
  # sessions and non-GET/HEAD/OPTIONS app requests are refused while true.

  diskQuotaEnforced @11 :Bool;
  # True when a filesystem project quota is enforcing the limit for this
  # grain (the grains filesystem supports project quotas and the grain has a
  # project id). When false, enforcement is the periodic size check.

  memoryPeak @12 :UInt64;
  # memory.peak high-water mark in bytes since the cgroup was created, when
  # the kernel exposes it (older kernels lack memory.peak); 0 when missing.

  memoryAnon @13 :UInt64;
  # memory.stat anon in bytes. Zero when memory.stat is missing.

  memoryFile @14 :UInt64;
  # memory.stat file in bytes (page cache). Zero when memory.stat is missing.

  memoryKernel @15 :UInt64;
  # memory.stat kernel in bytes. Zero when memory.stat is missing.

  memorySlab @16 :UInt64;
  # memory.stat slab in bytes. Zero when memory.stat is missing.

  memorySock @17 :UInt64;
  # memory.stat sock in bytes. Zero when memory.stat is missing.

  memoryShmem @18 :UInt64;
  # memory.stat shmem in bytes. Zero when memory.stat is missing.

  memoryEventsHigh @19 :UInt64;
  # memory.events high: times the high watermark was hit. Zero when
  # memory.events is missing.

  memoryEventsMax @20 :UInt64;
  # memory.events max: times the hard limit was hit. Zero when memory.events
  # is missing.

  memoryEventsOom @21 :UInt64;
  # memory.events oom: times an allocation triggered an OOM. Zero when
  # memory.events is missing.

  memoryEventsOomKill @22 :UInt64;
  # memory.events oom_kill: processes killed by the OOM killer. Zero when
  # memory.events is missing.

  sampledAtMillis @23 :UInt64;
  # Unix time in milliseconds at which the server read the counters; 0 when
  # available is false (nothing was sampled).
}

struct OfferedCapability {
  # One powerbox descriptor in a grain's offered list, as returned by
  # UiView.Controller.listCapabilities (M8-02).

  quality @0 :Text;
  # The descriptor's match quality: "preferred", "acceptable", or the enum
  # name of any future value. Descriptors marked "unacceptable" are omitted.

  tags @1 :List(OfferedCapabilityTag);
  # The descriptor's tags, decoded into the fields the settings page shows.
  # Arbitrary app-provided pointers in tag values are never passed through.
}

struct OfferedCapabilityTag {
  # One tag of an OfferedCapability (M8-02).

  id @0 :Text;
  # The tag id in hexadecimal, e.g. "0x0000000000000000".

  interfaceName @1 :Text;
  # The known interface name when the id names one Tempest knows
  # ("ApiSession", "IpNetwork"); empty otherwise.

  canonicalUrl @2 :Text;
  # Decoded ApiSession.PowerboxTag.canonicalUrl, when the tag is an ApiSession
  # tag with a readable value.

  authentication @3 :Text;
  # Decoded ApiSession.PowerboxTag.authentication, when present.

  oauthRequired @4 :Bool;
  # True when the decoded ApiSession tag carries an oauthScopes list (possibly
  # empty), meaning the API requires OAuth authentication.

  oauthScopes @5 :List(Text);
  # The OAuth scope names from the decoded ApiSession tag.

  unreadable @6 :Bool;
  # True when the tag value is present but cannot be decoded as the struct
  # the tag id names. The tag is still listed so the offer remains visible.
}

struct SavedCapabilityInfo {
  # One capability the grain saved, as returned by
  # UiView.Controller.listCapabilities (M8-02). It carries no token and no
  # object id: both are bearer material or internal ids the browser has no use
  # for. The hash prefix identifies the row for revokeCapability.

  tokenHashPrefix @0 :Data;
  # The first 8 bytes of sha256(token). Not usable as a token.

  label @1 :Text;
  # The app-supplied label, folded to one line and capped in length.

  kind @2 :Text;
  # "grainObject", "grainView", or "unknown" (see database.SavedCapability).

  created @3 :UInt64;
  # Unix timestamp (seconds) at which the ref was saved; 0 if unknown.

  providerGrainId @4 :Text;
  # The grain the saved reference points at (for a grainObject this is the
  # grain itself). Empty when the row has no grain.

  providerRole @5 :Text;
  # A summary of the role assigned on the provider grain, when the saved row
  # carries one. Empty today: Tempest's saved object refs have no role
  # assignment.
}
