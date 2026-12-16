package e2e

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
)

// testAppV2SPK returns the path to the signed v2 test-app package (same
// signing key, appVersion 1), skipping when it has not been built. `make
// test-app` builds both _build/test-app.spk and _build/test-app-v2.spk.
func testAppV2SPK(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../_build/test-app-v2.spk")
	require.NoError(t, err)
	if _, err := os.Stat(path); err != nil {
		t.Skip("_build/test-app-v2.spk is missing; run `make test-app`")
	}
	return path
}

// grainText GETs path on the grain host and returns the 200 body as text.
func grainText(t *testing.T, h *Harness, client *http.Client, grainID types.GrainID, path string) string {
	t.Helper()
	resp := h.GrainRequest(client, grainID, http.MethodGet, path, nil)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "GET %s: %s", path, body)
	return string(body)
}

// putNote writes the fake app's /note file through the grain host.
func putNote(t *testing.T, h *Harness, client *http.Client, grainID types.GrainID, payload string) {
	t.Helper()
	resp := h.GrainRequest(client, grainID, http.MethodPut, "/note",
		strings.NewReader(payload))
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "PUT /note: %s", body)
}

// TestJourneyRestartNewPid is journey 6: restart -> new pid -> app works.
// The container instance's pid is synthetic in the in-process double (see
// app.go); a real OS pid is covered by the privileged sandbox suite.
func TestJourneyRestartNewPid(t *testing.T) {
	t.Parallel()
	h, alice, grainID := ownerWithGrain(t)
	openGrainOK(t, h, alice, grainID)

	pidBefore := grainText(t, h, alice, grainID, "/pid")
	require.NotEmpty(t, pidBefore)

	const payload = "restart keeps this"
	putNote(t, h, alice, grainID, payload)

	h.RestartGrain(alice, grainID)
	openGrainOK(t, h, alice, grainID)

	pidAfter := grainText(t, h, alice, grainID, "/pid")
	assert.NotEqual(t, pidBefore, pidAfter,
		"restart must start a fresh container instance")
	assert.Equal(t, payload, grainText(t, h, alice, grainID, "/note"),
		"restart must keep the grain's data")
	assert.Equal(t, "Test!", grainText(t, h, alice, grainID, "/"),
		"the app must work after a restart")
	headers := whoAmI(t, h, alice, grainID)
	assert.Equal(t, "alice", headers["X-Sandstorm-Username"])
}

// TestRestartChangesPid asserts a second restart produces yet another
// container instance, so the observation is not a one-off toggle.
func TestRestartChangesPid(t *testing.T) {
	t.Parallel()
	h, alice, grainID := ownerWithGrain(t)
	openGrainOK(t, h, alice, grainID)

	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		if i > 0 {
			h.RestartGrain(alice, grainID)
			openGrainOK(t, h, alice, grainID)
		}
		pid := grainText(t, h, alice, grainID, "/pid")
		require.NotEmpty(t, pid)
		require.False(t, seen[pid],
			"container instance pid %q repeated across restarts", pid)
		seen[pid] = true
	}
}

// TestJourneyUpdateAppDataIntact is journey 7: install v2 -> update grain ->
// data intact, and the grain now runs v2.
func TestJourneyUpdateAppDataIntact(t *testing.T) {
	t.Parallel()
	v1Path := testAppSPK(t)
	v2Path := testAppV2SPK(t)

	h := New(t, Options{})
	alice := h.LoginDev("alice")
	pkgV1 := h.InstallSPK(v1Path)
	grainID := h.CreateGrain(pkgV1, "update journey")
	openGrainOK(t, h, alice, grainID)
	assert.Equal(t, "0", grainText(t, h, alice, grainID, "/version"),
		"a new grain runs the v1 package")

	const payload = "survives the app update"
	putNote(t, h, alice, grainID, payload)

	pkgV2 := h.InstallSPK(v2Path)
	require.NotEqual(t, pkgV1, pkgV2, "v2 must be a separate package row")

	ok, msg := h.UpdateApp(alice, grainID)
	require.True(t, ok, "updateApp refused the v2 upgrade: %s", msg)
	assert.NotContains(t, strings.ToLower(msg), "already up to date",
		"updateApp must actually switch to v2")

	openGrainOK(t, h, alice, grainID)
	assert.Equal(t, "1", grainText(t, h, alice, grainID, "/version"),
		"the grain must run the v2 package after updateApp")
	assert.Equal(t, payload, grainText(t, h, alice, grainID, "/note"),
		"the app's data must survive the update")
}

// TestJourneyUninstallBlockedByGrain is journey 8: uninstall blocked by a
// grain -> delete the grain -> uninstall succeeds.
func TestJourneyUninstallBlockedByGrain(t *testing.T) {
	t.Parallel()
	spkPath := testAppSPK(t)

	h := New(t, Options{})
	alice := h.LoginDev("alice")
	pkgID := h.InstallSPK(spkPath)
	grainID := h.CreateGrain(pkgID, "uninstall journey")
	openGrainOK(t, h, alice, grainID)

	ok, reason := h.UninstallPackage(alice, pkgID)
	require.False(t, ok, "uninstall must be refused while a grain uses the app")
	assert.Contains(t, strings.ToLower(reason), "grain", "refusal reason: %q", reason)

	h.TrashGrain(alice, grainID)
	h.DeleteGrainPermanently(alice, grainID)

	ok, reason = h.UninstallPackage(alice, pkgID)
	require.True(t, ok, "uninstall after deleting the grain failed: %s", reason)
	assert.Empty(t, reason)
	_, err := os.Stat(filepath.Join(h.packagesDir, pkgID))
	assert.True(t, os.IsNotExist(err), "the package directory must be removed")
}

// TestJourneyAnonymousVisitorRedeemsLink is journey 9: an anonymous visitor
// (guest identity) redeems a sharing link and sees the app with that
// identity.
func TestJourneyAnonymousVisitorRedeemsLink(t *testing.T) {
	t.Parallel()
	h, alice, grainID := ownerWithGrain(t)
	link := h.MakeSharingToken(alice, grainID, []bool{true}, "for a guest")

	guest := h.AnonymousClient()

	visitor, user, err := h.sessions(h.shellFor(guest))
	require.NoError(t, err)
	defer visitor.Release()
	assert.True(t, capnp.Client(visitor).IsValid(), "a guest gets a visitor session")
	assert.False(t, capnp.Client(user).IsValid(),
		"a guest must not get a UserSession capability")
	if capnp.Client(user).IsValid() {
		user.Release()
	}

	require.NoError(t, h.RedeemLink(guest, link),
		"an anonymous visitor must be able to redeem a share link")
	openGrainOK(t, h, guest, grainID)

	headers := whoAmI(t, h, guest, grainID)
	assert.True(t, strings.HasPrefix(headers["X-Sandstorm-Username"], "Anonymous "),
		"guest username header: %q", headers["X-Sandstorm-Username"])
	assert.Len(t, headers["X-Sandstorm-User-Id"], 32,
		"X-Sandstorm-User-Id is hex of 16 bytes")
	assert.NotEqual(t,
		IdentityHeaderForAccount(AccountIDForName("alice")),
		headers["X-Sandstorm-User-Id"],
		"the guest must not be identified as the link's owner")
	assert.Equal(t, "editor", headers["X-Sandstorm-Permissions"],
		"the redeemed link's permission reaches the guest's app session")
}

// TestJourneyLogoutRejectsSession is journey 10: logout -> session rejected.
// The revocation is checked with a fresh client carrying the old cookie, so
// a jar that simply forgot the cookie cannot hide whether the session died.
func TestJourneyLogoutRejectsSession(t *testing.T) {
	t.Parallel()
	h := New(t, Options{})
	alice := h.LoginDev("alice")
	rootU, err := url.Parse(h.rootURL("/"))
	require.NoError(t, err)
	cookies := alice.Jar.Cookies(rootU)
	require.NotEmpty(t, cookies, "login must set a session cookie")
	oldCookie := cookies[0]

	// The session works before logout.
	beforeResp := mustGet(t, alice, h.rootURL("/account/sessions"))
	beforeBody, _ := io.ReadAll(beforeResp.Body)
	beforeResp.Body.Close()
	require.Equal(t, http.StatusOK, beforeResp.StatusCode,
		"GET /account/sessions before logout: %s", beforeBody)

	resp := h.Logout(alice)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	assert.Equal(t, http.StatusSeeOther, resp.StatusCode, "POST /logout")
	assert.Empty(t, alice.Jar.Cookies(rootU),
		"logout must clear the session cookie")

	// A fresh client replaying the old cookie must be refused.
	fresh := h.newClient()
	req, err := http.NewRequest(http.MethodGet, h.rootURL("/account/sessions"), nil)
	require.NoError(t, err)
	req.Header.Set("Cookie", oldCookie.Name+"="+oldCookie.Value)
	afterResp, err := fresh.Do(req)
	require.NoError(t, err)
	_, _ = io.Copy(io.Discard, afterResp.Body)
	afterResp.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, afterResp.StatusCode,
		"the revoked session cookie must be rejected")
}

func mustGet(t *testing.T, client *http.Client, rawURL string) *http.Response {
	t.Helper()
	resp, err := client.Get(rawURL)
	require.NoError(t, err)
	return resp
}
