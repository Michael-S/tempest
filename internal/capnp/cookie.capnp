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
}
