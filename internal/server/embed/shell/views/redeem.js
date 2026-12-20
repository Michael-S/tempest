// Share-link redemption route action (M12-13).
//
// #/shared/<token> parses to the `shared` route (M12-03), which renders the
// default loading placeholder with title.loading_shared. Once a session exists
// (GET /shell/api/bootstrap has minted the guest cookie) the route redeems the
// token through POST /shell/api/share-links/redeem exactly once per
// (token, session) attempt. Success merges the returned grain, refreshes the
// snapshot and navigates to #/grain/<id>; failure appends the error and stays
// on the loading placeholder. Importing this module only registers handlers.

import { redeemShareLink, registerMessage } from "../state.js";

function maybeRedeemShareLink(st) {
  if (!st || !st.session) {
    return;
  }
  if (!st.focus || st.focus.name !== "shared") {
    return;
  }
  const token =
    st.focus.params && typeof st.focus.params.token === "string"
      ? st.focus.params.token
      : "";
  if (token === "") {
    return;
  }
  const attempt = st.redeemAttempt || { token: "", session: null };
  if (attempt.token === token && attempt.session === st.session) {
    return;
  }
  st.redeemAttempt = { token, session: st.session };
  void redeemShareLink(token);
}

// A route change starts the redeem (after bootstrap in the normal boot order).
registerMessage("Navigate", (st) => {
  maybeRedeemShareLink(st);
});

// A hash change that arrives before bootstrap resolves waits for the session;
// BootstrapLoaded then starts the pending redeem. No session (bootstrap
// failed) means no redeem call.
registerMessage("BootstrapLoaded", (st) => {
  maybeRedeemShareLink(st);
});
