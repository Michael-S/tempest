package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
)

// testAppSPK returns the path to the built test-app package, skipping when it
// has not been built (the script requires it; a bare `go test` does not).
func testAppSPK(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("../../_build/test-app.spk")
	require.NoError(t, err)
	if _, err := os.Stat(path); err != nil {
		t.Skip("_build/test-app.spk is missing; run `make test-app`")
	}
	return path
}

// ownerWithGrain starts a harness, logs in alice (user role), installs the
// test-app package and creates one grain.
func ownerWithGrain(t *testing.T) (*Harness, *http.Client, types.GrainID) {
	t.Helper()
	spkPath := testAppSPK(t)
	h := New(t, Options{})
	alice := h.LoginDev("alice")
	pkgID := h.InstallSPK(spkPath)
	grainID := h.CreateGrain(pkgID, "E2E grain")
	return h, alice, grainID
}

// openGrainOK opens the grain and assert the app answered 200.
func openGrainOK(t *testing.T, h *Harness, client *http.Client, grainID types.GrainID) {
	t.Helper()
	resp := h.OpenGrain(client, grainID)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	require.Equal(t, http.StatusOK, resp.StatusCode,
		"opening grain %s: %s", grainID, body)
}

// whoAmI requests /whoami on the grain host and decodes the header map the app
// observed.
func whoAmI(t *testing.T, h *Harness, client *http.Client, grainID types.GrainID) map[string]string {
	t.Helper()
	resp := h.GrainRequest(client, grainID, http.MethodGet, "/whoami", nil)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "GET /whoami: %s", body)
	var headers map[string]string
	require.NoError(t, json.Unmarshal(body, &headers), "body: %s", body)
	return headers
}

// TestJourneyInstallOpenWhoAmI is journey 1: install test-app -> create grain
// -> open -> /whoami shows the identity headers derived from UserInfo.
func TestJourneyInstallOpenWhoAmI(t *testing.T) {
	t.Parallel()
	h, alice, grainID := ownerWithGrain(t)

	resp := h.OpenGrain(alice, grainID)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assert.Equal(t, "Test!", string(body))
	assert.Equal(t, "some value", resp.Header.Get("X-Sandstorm-App-Custom-Header"))

	headers := whoAmI(t, h, alice, grainID)
	assert.Equal(t,
		IdentityHeaderForAccount(AccountIDForName("alice")),
		headers["X-Sandstorm-User-Id"],
		"identity id must be hex(sha256(account id)[:16])")
	assert.Equal(t, "alice", headers["X-Sandstorm-Username"])
	assert.Equal(t, "alice", headers["X-Sandstorm-Preferred-Handle"])
	assert.Equal(t, "editor", headers["X-Sandstorm-Permissions"])
	assert.Equal(t, "normal", headers["X-Sandstorm-Session-Type"])
	assert.NotEmpty(t, headers["X-Sandstorm-Tab-Id"])
}

// TestJourneyShareLinkOnePermission is journey 2: the owner mints a link with
// a permission set, user B redeems it, and B's app session sees that one
// permission.
func TestJourneyShareLinkOnePermission(t *testing.T) {
	t.Parallel()
	h, alice, grainID := ownerWithGrain(t)

	link := h.MakeSharingToken(alice, grainID, []bool{true}, "for bob")
	bob := h.LoginDev("bob")
	require.NoError(t, h.RedeemLink(bob, link))

	openGrainOK(t, h, bob, grainID)
	headers := whoAmI(t, h, bob, grainID)
	assert.Equal(t, "editor", headers["X-Sandstorm-Permissions"],
		"the redeemed link granted the app's one permission")
	assert.Equal(t,
		IdentityHeaderForAccount(AccountIDForName("bob")),
		headers["X-Sandstorm-User-Id"])
}

// TestJourneyRevokeLinkDeniesB is journey 3: after the owner revokes the link,
// B can no longer redeem it and the grain request is denied. (Revoking a link
// stops redemption; it deliberately does not remove a grant already redeemed
// from it - M2-03 - so B redeems only here after the revoke.)
func TestJourneyRevokeLinkDeniesB(t *testing.T) {
	t.Parallel()
	h, alice, grainID := ownerWithGrain(t)

	link := h.MakeSharingToken(alice, grainID, []bool{true}, "to revoke")
	h.RevokeSharingToken(alice, grainID, "to revoke")

	bob := h.LoginDev("bob")
	err := h.RedeemLink(bob, link)
	require.Error(t, err, "a revoked link must not be redeemable")
	assert.Contains(t, err.Error(), "expired or been revoked")

	// B is not in the grain's keyring, so resolving the view fails.
	_, err = h.viewForGrain(bob, grainID, false)
	require.Error(t, err, "B must not have a view of the grain")

	// And a raw grain request without a grant or grain session is denied.
	resp := h.GrainRequest(bob, grainID, http.MethodGet, "/", nil)
	defer resp.Body.Close()
	assert.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden},
		resp.StatusCode, "B's next grain request must be denied")
}

// TestJourneyRenameTrashRestoreDelete is journey 4: rename, trash, restore,
// then permanent delete, each observed through the shell API or HTTP.
func TestJourneyRenameTrashRestoreDelete(t *testing.T) {
	t.Parallel()
	h, alice, grainID := ownerWithGrain(t)

	h.RenameGrain(alice, grainID, "Renamed grain")
	view, err := h.viewForGrain(alice, grainID, false)
	require.NoError(t, err)
	assert.Equal(t, "Renamed grain", view.Title)
	view.Release()

	// Open before trashing, so the browser-side cookie exists and the trash
	// response can be observed on the grain host.
	openGrainOK(t, h, alice, grainID)

	h.TrashGrain(alice, grainID)
	_, err = h.viewForGrain(alice, grainID, false)
	require.Error(t, err, "a trashed grain must leave the live keyring")
	trashed, err := h.viewForGrain(alice, grainID, true)
	require.NoError(t, err, "a trashed grain must appear in trashedViews")
	trashed.Release()

	resp := h.GrainRequest(alice, grainID, http.MethodGet, "/", nil)
	resp.Body.Close()
	assert.Equal(t, http.StatusGone, resp.StatusCode,
		"an open tab must start failing with 410 once the grain is trashed")

	h.RestoreGrain(alice, grainID)
	view, err = h.viewForGrain(alice, grainID, false)
	require.NoError(t, err, "a restored grain returns to the live keyring")
	view.Release()
	openGrainOK(t, h, alice, grainID)

	h.TrashGrain(alice, grainID)
	h.DeleteGrainPermanently(alice, grainID)

	_, err = h.viewForGrain(alice, grainID, true)
	require.Error(t, err, "a deleted grain must leave trashedViews too")
	_, err = os.Stat(filepath.Join(h.grainsDir, string(grainID)))
	assert.True(t, os.IsNotExist(err), "the grain directory must be removed")

	resp = h.GrainRequest(alice, grainID, http.MethodGet, "/", nil)
	resp.Body.Close()
	assert.GreaterOrEqual(t, resp.StatusCode, 400,
		"a deleted grain must not serve the app any more")
}

// TestJourneyBackupRestoreDataIntact is journey 5: data written through the
// app is downloaded as a grain backup, restored as a new grain, and visible
// there unchanged.
func TestJourneyBackupRestoreDataIntact(t *testing.T) {
	t.Parallel()
	h, alice, grainID := ownerWithGrain(t)
	openGrainOK(t, h, alice, grainID)

	const payload = "precious data written through the app"
	put := h.GrainRequest(alice, grainID, http.MethodPut, "/note",
		strings.NewReader(payload))
	putBody, _ := io.ReadAll(put.Body)
	put.Body.Close()
	require.Equal(t, http.StatusOK, put.StatusCode, "PUT /note: %s", putBody)

	get := h.GrainRequest(alice, grainID, http.MethodGet, "/note", nil)
	data, _ := io.ReadAll(get.Body)
	get.Body.Close()
	require.Equal(t, http.StatusOK, get.StatusCode)
	require.Equal(t, payload, string(data))

	// Fetch the session's CSRF token from the shell bootstrap, then download
	// the grain backup over HTTP (M13-02: POST + X-Tempest-CSRF).
	bootReq, err := http.NewRequest(http.MethodGet,
		h.rootURL("/shell/api/bootstrap"), nil)
	require.NoError(t, err)
	bootResp, err := alice.Do(bootReq)
	require.NoError(t, err)
	bootBody, err := io.ReadAll(bootResp.Body)
	bootResp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, bootResp.StatusCode, "bootstrap: %s", bootBody)
	var boot struct {
		CSRF string `json:"csrf"`
	}
	require.NoError(t, json.Unmarshal(bootBody, &boot))
	require.NotEmpty(t, boot.CSRF)

	breq, err := http.NewRequest(http.MethodPost,
		h.rootURL("/grain/"+string(grainID)+"/backup"), nil)
	require.NoError(t, err)
	breq.Header.Set("X-Tempest-CSRF", boot.CSRF)
	bresp, err := alice.Do(breq)
	require.NoError(t, err)
	zipData, err := io.ReadAll(bresp.Body)
	bresp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, bresp.StatusCode, "backup: %s", zipData)
	assert.Equal(t, "application/zip", bresp.Header.Get("Content-Type"))

	// Restore it as a new grain.
	rreq, err := http.NewRequest(http.MethodPost, h.rootURL("/grain/restore"),
		bytes.NewReader(zipData))
	require.NoError(t, err)
	rreq.Header.Set("Content-Type", "application/zip")
	rresp, err := alice.Do(rreq)
	require.NoError(t, err)
	rbody, _ := io.ReadAll(rresp.Body)
	rresp.Body.Close()
	require.Equal(t, http.StatusCreated, rresp.StatusCode, "restore: %s", rbody)
	var restored struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(rbody, &restored))
	require.NotEmpty(t, restored.ID)
	require.NotEqual(t, string(grainID), restored.ID)
	newID := types.GrainID(restored.ID)

	openGrainOK(t, h, alice, newID)
	get2 := h.GrainRequest(alice, newID, http.MethodGet, "/note", nil)
	data2, _ := io.ReadAll(get2.Body)
	get2.Body.Close()
	require.Equal(t, http.StatusOK, get2.StatusCode)
	assert.Equal(t, payload, string(data2), "restored grain must keep the app's data")
}

// TestHarnessUsesTempLocalstatedir asserts the harness points every data path
// at its own temp tree and leaves the compiled production paths untouched.
func TestHarnessUsesTempLocalstatedir(t *testing.T) {
	t.Parallel()
	prodPath := config.Localstatedir
	h := New(t, Options{})

	assert.NotEqual(t, prodPath, h.Dir)
	assert.NotEqual(t, config.PackagesDir, h.packagesDir)
	for _, d := range []string{
		h.tempDir, h.packagesDir, h.grainsDir, h.backupsDir,
		h.avatarsDir, h.orgsDir, h.indexDir,
	} {
		assert.True(t, strings.HasPrefix(d, h.Dir),
			"data directory %q must live under the harness temp dir %q", d, h.Dir)
	}
	_, err := os.Stat(filepath.Join(h.Dir, "sandstorm", "sandstorm.sqlite3"))
	require.NoError(t, err, "the database must be in the temp localstatedir")
	_, err = os.Stat(filepath.Join(h.Dir, "sandstorm", "session-key"))
	require.NoError(t, err, "the session key must be in the temp localstatedir")
	assert.Equal(t, prodPath, config.Localstatedir,
		"the harness must not mutate the compiled production path")
	h.Close()
}

// TestHarnessCleanupLeavesNoProcesses runs a grain and then closes the harness,
// asserting no tempest-sandbox-launcher process survives it.
func TestHarnessCleanupLeavesNoProcesses(t *testing.T) {
	spkPath := testAppSPK(t)
	h := New(t, Options{})
	alice := h.LoginDev("alice")
	pkgID := h.InstallSPK(spkPath)
	grainID := h.CreateGrain(pkgID, "cleanup grain")
	openGrainOK(t, h, alice, grainID)
	h.Close()

	// Only inspect launchers whose parent is this test process: a real
	// tempest systemd service running on the host has its own launchers,
	// and this harness (in-process fake containers) must not touch or
	// report them.
	out, err := exec.Command("pgrep", "-P", strconv.Itoa(os.Getpid()),
		"-f", "tempest-sandbox-launcher").Output()
	if err != nil {
		if _, ok := err.(*exec.ExitError); ok {
			return // pgrep exits 1 when nothing matched
		}
		t.Fatalf("running pgrep: %v", err)
	}
	t.Fatalf("leaked tempest-sandbox-launcher processes:\n%s", out)
}
