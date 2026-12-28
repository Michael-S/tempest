@0xbbb10ce386c6624a;
# This file defines the schema for data stored in cookies;
# the code for managing these is in the package
# `internal/server/session`.

using Go = import "/go.capnp";
$Go.package("cookie");
$Go.import("zenhack.net/go/tempest/internal/capnp/cookie");

struct UserSession {
  # Session cookie for a user's login. Stored in the
  # "sandstorm-user-session" cookie.

  sessionId @2 :Data;
  # Randomized session id

  credential :group {
    # Details about the credential that was used to log in.
    type @0 :Text;
    scopedId @1 :Text;
  }
}

struct GrainSession {
  # Session cookie for a user's session on a ui-* subdomain for
  # a given grain. Stored in the "sandstorm-grain-session"
  # cookie.

  grainId @0 :Text;
  # The grain id

  sessionId @1 :Data;
  # The session id (from UserSession)

  accountId @2 :Text;
  # The id of the account that owned sessionId when this cookie was
  # minted. The server re-checks this account's grants against the
  # database on every request; the cookie supplies identity only.
  # Cookies minted before this field existed unseal with an empty
  # string, which is treated as "no access".

  tabId @3 :Text;
  # Identifies the browser tab this session belongs to (from the
  # shell's sessionStorage). Sandstorm exposes it to apps as
  # UiView.newSession's tabId so an app can keep per-tab state.
  # Cookies minted before this field existed unseal with an empty
  # string; the server replaces it with a fresh id.

  powerbox @4 :PowerboxSession;
  # Set when this session was minted for an embedded powerbox provider
  # iframe (M17-12). An ordinary grain session has a null purpose and keeps
  # the ordinary UiView.newSession behaviour. The cookie only selects the
  # purpose; the server revalidates it against the live grant and the
  # provider session registry on every request.

  viewId @5 :Text;
  # Empty for the grain's root view. For a saved view, the caller's keyring
  # view id; the server re-resolves and re-authorizes it on every request.
}

struct PowerboxSession {
  # Purpose of a grain session minted for the powerbox provider UI.

  kind @0 :Text;
  # "request" (UiView.newRequestSession) or "offer" (UiView.newOfferSession).

  requestingGrainId @1 :Text;
  # The grain whose app asked for (or offered) the capability.

  queryIndex @2 :UInt32;
  # Index of the query descriptor that matched this provider.

  offerToken @3 :Text;
  # The powerbox offer token this session is responding to (offer kind).

  tabId @4 :Text;
  # The requesting tab's id: the provider sees the same tabId as the
  # requesting grain (grain.capnp's newRequestSession/newOfferSession note).

  sessionId @5 :Text;
  # Opaque id of the server-side provider session registry entry (never
  # logged); the entry holds the query descriptors and minted request tokens.
}

struct AuthState {
  # Short-lived state cookie for a login-provider redirect (OAuth and
  # friends). Stored in "tempest-auth-state-<providerType>", scoped to
  # /login/<providerType> so it is never sent to any other route.

  providerType @0 :Text;
  # The provider whose /login/<type> route wrote this cookie.

  state @1 :Text;
  # Random value echoed back in the callback's ?state= parameter.

  pkceVerifier @2 :Text;
  # PKCE code verifier; its S256 challenge went to the provider.

  inviteToken @3 :Text;
  # Invite token carried through the provider flow, empty when the login
  # did not start from an invite link.

  issuedAt @4 :Int64;
  # Unix seconds at which the cookie was written. The server checks the
  # five-minute window itself; the cookie's Max-Age is only a hint.

  nonce @5 :Text;
  # OpenID Connect nonce sent as ?nonce= by OIDC logins and checked against
  # the ID token's `nonce` claim. Cookies written before this field existed
  # unseal with an empty string; non-OIDC providers do not use it.

  guestAccountId @6 :Text;
  # Guest account id carried through a provider redirect when the login
  # started with a guest-conversion intent (M17-21). Empty otherwise; cookies
  # written before this field existed unseal with an empty string.
}

struct ConvertIntent {
  # Sealed cookie recording a guest's request to convert to a named account
  # (M17-21). Stored in "tempest-convert-intent" for 15 minutes.

  guestAccountId @0 :Text;
  # The live guest account the visitor asked to save.

  issuedAt @1 :Int64;
  # Unix seconds at which the cookie was written; the server enforces the
  # 15-minute window itself.
}

struct PendingConversion {
  # Sealed cookie written after a login completes with a guest conversion
  # intent (M17-21). Stored in "tempest-conversion-pending" for 15 minutes and
  # bound to the target account's session.

  guestAccountId @0 :Text;
  # The guest account still to be merged into the target.

  targetAccountId @1 :Text;
  # The named account the login resolved to; must match the live session.

  targetCreated @2 :Bool;
  # True when the login created the target account (audit action
  # account.convert), false when the target pre-existed (account.merge).

  issuedAt @3 :Int64;
  # Unix seconds at which the cookie was written; the server enforces the
  # 15-minute window itself.
}
