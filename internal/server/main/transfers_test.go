package servermain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// The transfer tests share the package-level temp/grains directories, so none
// of them may run in parallel (overrideDataDirs already assumes sequential).

// transferRequest performs one root-host request, optionally with a session
// cookie (and its CSRF header for non-GET methods) or a transfer bearer token.
func transferRequest(
	t *testing.T,
	srv *server,
	method, path string,
	body any,
	cookie *http.Cookie,
	bearer string,
) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		rdr = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "http://example.com"+path, rdr)
	req.Host = "example.com"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
		if method != http.MethodGet {
			req.Header.Set("X-Tempest-CSRF", csrfFor(t, srv, cookie))
		}
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return serveHTTP(t, srv, req)
}

// createOutgoingTransfer calls POST /transfers/outgoing and decodes the
// response.
func createOutgoingTransfer(
	t *testing.T,
	srv *server,
	cookie *http.Cookie,
	body transferOutgoingRequest,
) transferOutgoingResponse {
	t.Helper()
	rec := transferRequest(t, srv, http.MethodPost, "/transfers/outgoing", body, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp transferOutgoingResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp
}

// transferSourceFixture sets up a server with the app package, account alice
// (owner of grain123) and a login cookie. seedBackupGrain commits an app123
// version 7 package, alice's account/credential and grain123.
func transferSourceFixture(t *testing.T) (database.DB, *server, *http.Cookie) {
	t.Helper()
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	cred := seedBackupGrain(t, db, "Alpha")
	cookie, _ := loginDev(t, srv, string(cred.ScopedID), "")
	return db, srv, cookie
}

// transferDestFixture sets up a second server with account bob and,
// optionally, the app123 package.
func transferDestFixture(t *testing.T, withPackage bool) (database.DB, *server, *http.Cookie) {
	t.Helper()
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	if withPackage {
		seedRestoreApp(t, db, 7)
	}
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	cookie, _ := loginDev(t, srv, "bob", "")
	return db, srv, cookie
}

// transferSourceServer exposes src over a real httptest HTTP server (for the
// two-server round trip) and points the transfer client at it. The handler
// wrapper sets Host to example.com, the server's configured root domain.
func transferSourceServer(t *testing.T, src *server) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "example.com"
		src.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	old := transferHTTPTransport
	transferHTTPTransport = ts.Client().Transport
	t.Cleanup(func() { transferHTTPTransport = old })
	return ts
}

// pollTransfer GETs /transfers/{id} until done returns true.
func pollTransfer(
	t *testing.T,
	srv *server,
	cookie *http.Cookie,
	id string,
	done func(transferJSON) bool,
) transferJSON {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last transferJSON
	for time.Now().Before(deadline) {
		rec := transferRequest(t, srv, http.MethodGet, "/transfers/"+id, nil, cookie, "")
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &last))
		if done(last) {
			return last
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for transfer %s; last state: %+v", id, last)
	return last
}

func TestTransferTokenHashedAndExpiredRejected(t *testing.T) {
	overrideDataDirs(t)
	db, srv, cookie := transferSourceFixture(t)
	resp := createOutgoingTransfer(t, srv, cookie, transferOutgoingRequest{GrainIDs: []string{"grain123"}})

	assert.Len(t, resp.Token, 64)
	assert.True(t, validTransferToken(resp.Token), "token must be 64 lowercase hex chars")
	assert.Contains(t, resp.ListURL, "/transfers/list")
	assert.Contains(t, resp.BackupURL, "/transfers/backup/")
	rawToken, err := hex.DecodeString(resp.Token)
	require.NoError(t, err)
	require.Len(t, rawToken, 32)
	wantHash := sha256.Sum256([]byte(resp.Token))

	tx, err := db.Begin()
	require.NoError(t, err)
	tr, err := tx.TransferByID(resp.ID)
	require.NoError(t, err)
	tx.Rollback()
	assert.Equal(t, wantHash[:], tr.TokenHash, "only the sha256 hash may be stored")
	assert.Empty(t, tr.TokenSealed, "outgoing transfers need no sealed token")
	assert.Equal(t, database.TransferStatusActive, tr.Status)

	// The token works for the list, and the list/detail JSON never repeats it.
	rec := transferRequest(t, srv, http.MethodGet, "/transfers/list", nil, nil, resp.Token)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.NotContains(t, rec.Body.String(), resp.Token)
	rec = transferRequest(t, srv, http.MethodGet, "/transfers", nil, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), resp.Token,
		"the listing must never expose a token after creation")
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/"+resp.ID, nil, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), resp.Token)

	// A cookie alone must not authenticate a bearer route (R5), and neither
	// must a token from a different hash.
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/list", nil, cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code, "cookie must not authenticate bearer routes")
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/list", nil, nil, strings.Repeat("0", 64))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/backup/grain123", nil, cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// An expired token is rejected by both pull routes.
	oldTTL := transferTokenTTL
	transferTokenTTL = -time.Second
	t.Cleanup(func() { transferTokenTTL = oldTTL })
	expired := createOutgoingTransfer(t, srv, cookie, transferOutgoingRequest{GrainIDs: []string{"grain123"}})
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/list", nil, nil, expired.Token)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/backup/grain123", nil, nil, expired.Token)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// The purge sweep marks it expired and, later, deletes finished history.
	srv.expireAndCleanupTransfers(time.Now())
	tx, err = db.Begin()
	require.NoError(t, err)
	tr, err = tx.TransferByID(expired.ID)
	require.NoError(t, err)
	tx.Rollback()
	assert.Equal(t, database.TransferStatusExpired, tr.Status)
	srv.expireAndCleanupTransfers(time.Now().Add(transferCompletedRetention + time.Hour))
	tx, err = db.Begin()
	require.NoError(t, err)
	_, err = tx.TransferByID(expired.ID)
	require.ErrorIs(t, err, database.ErrNoSuchTransfer)
	tx.Rollback()
}

func TestTransferListOnlyOwnedLiveGrains(t *testing.T) {
	overrideDataDirs(t)
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	seedRestoreApp(t, db, 7) // package app123 + id_alice account/credential
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	cookie, _ := loginDev(t, srv, "id_alice", "")

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grainA", PkgID: "pkg123", OwnerID: "id_alice", Title: "Alpha",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grainB", PkgID: "pkg123", OwnerID: "id_alice", Title: "Beta",
	}))
	require.NoError(t, tx.TrashGrain("grainB", time.Now()))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grainC", PkgID: "pkg123", OwnerID: "id_alice", Title: "Gamma",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grainD", PkgID: "pkg123", OwnerID: "id_bob", Title: "Shared to Alice",
	}))
	// Alice holds a grant on Bob's grain; a shared grain must still not be
	// exportable by the grantee.
	require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grainD", []bool{true}))
	require.NoError(t, tx.Commit())

	resp := createOutgoingTransfer(t, srv, cookie, transferOutgoingRequest{GrainIDs: []string{"grainA", "grainC"}})
	rec := transferRequest(t, srv, http.MethodGet, "/transfers/list", nil, nil, resp.Token)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var listed struct {
		Grains []transferListGrainJSON `json:"grains"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	require.Len(t, listed.Grains, 2)
	assert.Equal(t, "grainA", listed.Grains[0].ID)
	assert.Equal(t, "grainC", listed.Grains[1].ID)
	for _, g := range listed.Grains {
		assert.Equal(t, "app123", g.AppID)
		assert.Equal(t, uint32(7), g.AppVersion)
	}

	// Explicitly naming a trashed or another account's grain is refused, not
	// silently dropped.
	for _, bad := range []string{"grainB", "grainD", "no_such_grain"} {
		rec = transferRequest(t, srv, http.MethodPost, "/transfers/outgoing",
			transferOutgoingRequest{GrainIDs: []string{bad}}, cookie, "")
		assert.Equal(t, http.StatusNotFound, rec.Code, "grain %q", bad)
	}

	// Trashing a selected grain after the token exists removes it from the
	// list and refuses its backup, without touching other grains.
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/outgoing",
		transferOutgoingRequest{GrainIDs: []string{"grainA"}}, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code)
	var single transferOutgoingResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &single))
	tx, err = db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.TrashGrain("grainA", time.Now()))
	require.NoError(t, tx.Commit())
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/list", nil, nil, single.Token)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	assert.Empty(t, listed.Grains)
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/backup/grainA", nil, nil, single.Token)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestTransferCrossUserTokenCannotList(t *testing.T) {
	overrideDataDirs(t)
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	seedRestoreApp(t, db, 7) // id_alice + package app123; grain123 is alice's
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	aliceCookie, _ := loginDev(t, srv, "id_alice", "")
	bobCookie, _ := loginDev(t, srv, "bob", "")

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain123", PkgID: "pkg123", OwnerID: "id_alice", Title: "Alice's grain",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grainBob", PkgID: "pkg123", OwnerID: "id_bob", Title: "Bob's grain",
	}))
	require.NoError(t, tx.Commit())

	bobTransfer := createOutgoingTransfer(t, srv, bobCookie, transferOutgoingRequest{})
	rec := transferRequest(t, srv, http.MethodGet, "/transfers/list", nil, nil, bobTransfer.Token)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var listed struct {
		Grains []transferListGrainJSON `json:"grains"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	require.Len(t, listed.Grains, 1)
	assert.Equal(t, "grainBob", listed.Grains[0].ID, "bob's token must list only bob's grains")
	for _, g := range listed.Grains {
		assert.NotEqual(t, "grain123", g.ID)
	}

	// Bob's token cannot pull Alice's grain even though it is on the same
	// server, and Alice's transfer is invisible to Bob's sibling account.
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/backup/grain123", nil, nil, bobTransfer.Token)
	assert.Equal(t, http.StatusNotFound, rec.Code)
	aliceTransfer := createOutgoingTransfer(t, srv, aliceCookie, transferOutgoingRequest{})
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/"+aliceTransfer.ID, nil, bobCookie, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/outgoing/"+aliceTransfer.ID+"/cancel",
		nil, bobCookie, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestTransfersRejectPrivateNetworkAndDnsRebinding(t *testing.T) {
	// URL shape rules (R2/R3).
	okURLs := map[string]string{
		"https://peer.example":      "https://peer.example",
		"https://peer.example/":     "https://peer.example",
		"http://localhost:8080":     "http://localhost:8080",
		"http://127.0.0.1:9000":     "http://127.0.0.1:9000",
		"https://peer.example:8443": "https://peer.example:8443",
	}
	for raw, want := range okURLs {
		u, err := validateTransferServerURL(raw)
		require.NoError(t, err, raw)
		assert.Equal(t, want, u.String(), raw)
	}
	for _, raw := range []string{
		"", "ftp://peer.example", "http://peer.example",
		"https://peer.example/path", "https://peer.example/?q=1",
		"https://peer.example?q=1", "https://user:pass@peer.example",
		"https:///nohost",
	} {
		_, err := validateTransferServerURL(raw)
		assert.Error(t, err, "validateTransferServerURL(%q)", raw)
	}

	// The transfer policy has its own private-network opt-in; the generic app
	// network setting never opens it, and loopback/link-local stay denied.
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	srv.settings = testSettingsSource{fakeSource{"ALLOW_PRIVATE_NETWORK": "true"}}
	if err := srv.transferPolicy().Check("10.0.0.1"); !errors.Is(err, errAddressDenied) {
		t.Errorf("Check(10.0.0.1) with only ALLOW_PRIVATE_NETWORK = %v, want errAddressDenied", err)
	}
	srv.settings = testSettingsSource{fakeSource{"TRANSFERS_ALLOW_PRIVATE": "true"}}
	if err := srv.transferPolicy().Check("10.0.0.1"); err != nil {
		t.Errorf("Check(10.0.0.1) with TRANSFERS_ALLOW_PRIVATE = %v, want nil", err)
	}
	for _, host := range []string{"127.0.0.1", "169.254.169.254", "::1"} {
		if err := srv.transferPolicy().Check(host); !errors.Is(err, errAddressDenied) {
			t.Errorf("Check(%s) with TRANSFERS_ALLOW_PRIVATE = %v, want errAddressDenied", host, err)
		}
	}

	// The allowlist restricts destinations and sources.
	srv.settings = testSettingsSource{fakeSource{"TRANSFERS_ALLOWED_HOSTS": "peer.example,other.example:8443"}}
	if _, err := srv.validateTransferDestination("https://peer.example"); err != nil {
		t.Errorf("allowed destination rejected: %v", err)
	}
	if _, err := srv.validateTransferDestination("https://evil.example"); err == nil {
		t.Error("destination outside the allowlist was accepted")
	}
	if !srv.transferHostAllowed("other.example", "other.example:8443") {
		t.Error("host:port allowlist entry did not match")
	}
	if srv.transferHostAllowed("evil.example", "evil.example:443") {
		t.Error("host outside the allowlist matched")
	}

	// DNS rebinding: the transport dials only the checked address from the
	// first lookup; a second answer that would be loopback is never consulted.
	r := &fakeResolver{answersFn: func(call int) []string {
		if call == 1 {
			return []string{"93.184.216.34"}
		}
		return []string{"127.0.0.1"}
	}}
	d := &recordingDialer{conn: newPipeConn(t)}
	pd := &policyDialer{
		policy: networkPolicy{
			settings:       fakeSource{"TRANSFERS_ALLOW_PRIVATE": "false"},
			privateSetting: transferAllowPrivateSetting,
			resolver:       r,
		},
		timeout: time.Second,
		dialer:  d,
	}
	tr := installURLTransportFor(pd)
	defer tr.CloseIdleConnections()
	conn, err := tr.DialContext(context.Background(), "tcp", "peer.example:443")
	require.NoError(t, err)
	_ = conn.Close()
	require.Len(t, d.addrs, 1)
	assert.Equal(t, "tcp 93.184.216.34:443", d.addrs[0],
		"the dialer must receive the checked IP literal, never the hostname")
	assert.Equal(t, 1, r.calls, "the resolver must be consulted once (pinning)")

	// A resolver whose answer is private is refused before any dial.
	privResolver := &fakeResolver{answers: map[string][]string{"peer.example": {"10.0.0.7"}}}
	privDialer := &recordingDialer{conn: newPipeConn(t)}
	pdPrivate := &policyDialer{
		policy: networkPolicy{
			settings:       fakeSource{},
			privateSetting: transferAllowPrivateSetting,
			resolver:       privResolver,
		},
		timeout: time.Second,
		dialer:  privDialer,
	}
	_, _, err = pdPrivate.DialContext(context.Background(), "peer.example", 443)
	assert.True(t, errors.Is(err, errAddressDenied), "error = %v, want errAddressDenied", err)
	assert.Empty(t, privDialer.addrs, "no connection may be attempted")

	// The handler refuses a private literal source with the production
	// policy (no test transport) before any fetch.
	old := transferHTTPTransport
	transferHTTPTransport = nil
	t.Cleanup(func() { transferHTTPTransport = old })
	srv.settings = testSettingsSource{fakeSource{"TRANSFERS_ENABLED": "true"}}
	bobCred := devCred("bob")
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, bobCred)
	cookie := addLiveSession(t, srv, srv.sessionStore, bobCred)
	rec := transferRequest(t, srv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: "https://10.0.0.1", Token: strings.Repeat("ab", 32)},
		cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), "network policy")

	// The allowlist rejection is a 403 too, before the policy or a fetch.
	srv.settings = testSettingsSource{fakeSource{"TRANSFERS_ENABLED": "true", "TRANSFERS_ALLOWED_HOSTS": "allowed.example"}}
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: "https://blocked.example", Token: strings.Repeat("ab", 32)},
		cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "TRANSFERS_ALLOWED_HOSTS")
}

func TestTransferEndToEndRestoresGrain(t *testing.T) {
	overrideDataDirs(t)
	_, srcSrv, aliceCookie := transferSourceFixture(t)
	sandbox := filepath.Join(grainsDir, "grain123", "sandbox")
	require.NoError(t, os.MkdirAll(filepath.Join(sandbox, "sub"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(sandbox, "sub", "file.txt"),
		[]byte("hello transfer"), 0644))

	dstDB, dstSrv, bobCookie := transferDestFixture(t, true)
	ts := transferSourceServer(t, srcSrv)

	out := createOutgoingTransfer(t, srcSrv, aliceCookie, transferOutgoingRequest{})
	assert.Equal(t, "http://example.com/transfers/list", out.ListURL)

	// Preview: fetches the remote list, stores nothing.
	rec := transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: ts.URL, Token: out.Token}, bobCookie, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var preview struct {
		Grains []transferRemoteGrain `json:"grains"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &preview))
	require.Len(t, preview.Grains, 1)
	assert.Equal(t, "grain123", preview.Grains[0].ID)
	assert.Equal(t, "app123", preview.Grains[0].AppID)
	assert.Equal(t, uint32(7), preview.Grains[0].AppVersion)
	assert.Equal(t, "Alpha", preview.Grains[0].Title)

	// Select the grain: incoming transfer starts and restores it.
	rec = transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: ts.URL, Token: out.Token, Grains: []string{"grain123"}},
		bobCookie, "")
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	var created transferJSON
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	require.Equal(t, database.TransferDirectionIncoming, created.Direction)

	final := pollTransfer(t, dstSrv, bobCookie, created.ID, func(tr transferJSON) bool {
		return tr.Status == database.TransferStatusCompleted ||
			tr.Status == database.TransferStatusFailed ||
			tr.Status == database.TransferStatusCancelled
	})
	assert.Equal(t, database.TransferStatusCompleted, final.Status, "transfer: %+v", final)
	require.Len(t, final.Grains, 1)
	assert.Equal(t, database.TransferGrainDone, final.Grains[0].Status, "grain: %+v", final.Grains[0])
	localID := final.Grains[0].LocalGrainID
	require.Len(t, localID, 22)

	assert.Equal(t, 1, countAccountGrains(t, dstDB, "id_bob"))
	restored := filepath.Join(grainsDir, localID, "sandbox", "sub", "file.txt")
	data, err := os.ReadFile(restored)
	require.NoError(t, err)
	assert.Equal(t, "hello transfer", string(data))

	// Audit rows name the transfer/grain, never the token.
	rows := auditRows(t, dstDB)
	actions := map[string]bool{}
	for _, row := range rows {
		actions[row.Action] = true
		assert.NotContains(t, row.Detail, out.Token)
		assert.NotContains(t, row.Target, out.Token)
	}
	assert.True(t, actions[auditActionTransferIncomingCreate], "missing incoming create audit")
	assert.True(t, actions[auditActionTransferComplete], "missing complete audit")

	// The source's history and audit also exist and hide the token.
	rec = transferRequest(t, srcSrv, http.MethodGet, "/transfers", nil, aliceCookie, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), out.Token)
	var history struct {
		Transfers []transferJSON `json:"transfers"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &history))
	require.Len(t, history.Transfers, 1)
	assert.Equal(t, database.TransferDirectionOutgoing, history.Transfers[0].Direction)
	assert.Equal(t, database.TransferStatusActive, history.Transfers[0].Status)
}

func TestTransferMissingAppRejectedWithoutDbChange(t *testing.T) {
	overrideDataDirs(t)
	_, srcSrv, aliceCookie := transferSourceFixture(t)
	dstDB, dstSrv, bobCookie := transferDestFixture(t, false) // no app123 installed
	ts := transferSourceServer(t, srcSrv)

	out := createOutgoingTransfer(t, srcSrv, aliceCookie, transferOutgoingRequest{})
	rec := transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: ts.URL, Token: out.Token, Grains: []string{"grain123"}},
		bobCookie, "")
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	var created transferJSON
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))

	final := pollTransfer(t, dstSrv, bobCookie, created.ID, func(tr transferJSON) bool {
		return tr.Status == database.TransferStatusCompleted ||
			tr.Status == database.TransferStatusFailed ||
			tr.Status == database.TransferStatusCancelled
	})
	assert.Equal(t, database.TransferStatusFailed, final.Status)
	require.Len(t, final.Grains, 1)
	assert.Equal(t, database.TransferGrainFailed, final.Grains[0].Status)
	assert.Contains(t, final.Grains[0].Reason, "not installed")
	assert.Empty(t, final.Grains[0].LocalGrainID)

	// No grain row/directory was created and no temp file was left behind.
	assert.Zero(t, countAccountGrains(t, dstDB, "id_bob"))
	tx, err := dstDB.Begin()
	require.NoError(t, err)
	pkgs, err := tx.PackagesByAppId("app123")
	require.NoError(t, err)
	assert.Empty(t, pkgs, "a transfer must never auto-install an app")
	tx.Rollback()
	entries, err := os.ReadDir(grainsDir)
	if err == nil {
		assert.Empty(t, entries)
	} else {
		assert.True(t, os.IsNotExist(err), "unexpected grains dir error: %v", err)
	}
	tmpEntries, err := os.ReadDir(tempDir)
	require.NoError(t, err)
	assert.Empty(t, tmpEntries)
}

func TestTransferRestoreStagingCleansOnFailure(t *testing.T) {
	overrideDataDirs(t)
	dstDB, dstSrv, bobCookie := transferDestFixture(t, true)

	// A misleading remote backup: a well-formed Sandstorm metadata entry and
	// a data/ tree with a traversal entry. Extraction must reject it and the
	// staging directory and temp download must be removed.
	metaBytes := restoreMetadata(t, "Evil", "app123", 7)
	framed, err := frameGrainBackupMetadata(metaBytes)
	require.NoError(t, err)
	evilZip := buildRestoreZip(t,
		zipEntry{name: "metadata", body: framed},
		zipEntry{name: "data/", mode: os.ModeDir | 0755},
		zipEntry{name: "data/ok.txt", body: []byte("ok")},
		zipEntry{name: "../../escape.txt", body: []byte("bad")},
	)

	old := transferHTTPTransport
	t.Cleanup(func() { transferHTTPTransport = old })
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/transfers/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"grains": []transferRemoteGrain{{
				ID: "remotegrain1", AppID: "app123", AppVersion: 7, Title: "Evil", Size: 123,
			}}})
		case strings.HasPrefix(r.URL.Path, "/transfers/backup/"):
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(evilZip)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	transferHTTPTransport = ts.Client().Transport

	rec := transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: ts.URL, Token: strings.Repeat("ab", 32),
			Grains: []string{"remotegrain1"}}, bobCookie, "")
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	var created transferJSON
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))

	final := pollTransfer(t, dstSrv, bobCookie, created.ID, func(tr transferJSON) bool {
		return tr.Status == database.TransferStatusCompleted ||
			tr.Status == database.TransferStatusFailed ||
			tr.Status == database.TransferStatusCancelled
	})
	assert.Equal(t, database.TransferStatusFailed, final.Status)
	require.Len(t, final.Grains, 1)
	assert.Equal(t, database.TransferGrainFailed, final.Grains[0].Status)
	assert.NotEmpty(t, final.Grains[0].Reason)

	assert.Zero(t, countAccountGrains(t, dstDB, "id_bob"))
	entries, err := os.ReadDir(grainsDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "a failed restore must leave no staging or grain directory")
	tmpEntries, err := os.ReadDir(tempDir)
	require.NoError(t, err)
	assert.Empty(t, tmpEntries, "the temp download must be removed")
	_, statErr := os.Stat(filepath.Join(grainsDir, "escape.txt"))
	assert.True(t, os.IsNotExist(statErr), "the traversal entry must not be written")
}

func TestTransferCancelledBeforeDownload(t *testing.T) {
	overrideDataDirs(t)
	dstDB, dstSrv, bobCookie := transferDestFixture(t, true)

	started := make(chan struct{})
	release := make(chan struct{})
	old := transferHTTPTransport
	t.Cleanup(func() { transferHTTPTransport = old })
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/transfers/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"grains": []transferRemoteGrain{{
				ID: "remotegrain1", AppID: "app123", AppVersion: 7, Title: "Slow",
			}}})
		case strings.HasPrefix(r.URL.Path, "/transfers/backup/"):
			close(started)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	transferHTTPTransport = ts.Client().Transport
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	rec := transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: ts.URL, Token: strings.Repeat("ab", 32),
			Grains: []string{"remotegrain1"}}, bobCookie, "")
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	var created transferJSON
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("worker never requested the backup")
	}

	// The concurrency limit (default 1) refuses a second incoming transfer
	// while this one is running.
	rec = transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: ts.URL, Token: strings.Repeat("ab", 32),
			Grains: []string{"remotegrain1"}}, bobCookie, "")
	assert.Equal(t, http.StatusTooManyRequests, rec.Code, "body: %s", rec.Body.String())

	// Cancel while the download is in flight: the request context ends, the
	// worker marks the grain cancelled and no grain is created.
	rec = transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming/"+created.ID+"/cancel",
		nil, bobCookie, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	final := pollTransfer(t, dstSrv, bobCookie, created.ID, func(tr transferJSON) bool {
		return tr.Status == database.TransferStatusCancelled
	})
	assert.Equal(t, database.TransferStatusCancelled, final.Status)
	require.Len(t, final.Grains, 1)
	assert.Equal(t, database.TransferGrainCancelled, final.Grains[0].Status)
	assert.Empty(t, final.Grains[0].LocalGrainID)
	assert.NotNil(t, final.CancelledAt)

	// Cancellation is idempotent and the canceled transfer can start a new
	// one (the active slot was released).
	rec = transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming/"+created.ID+"/cancel",
		nil, bobCookie, "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Zero(t, countAccountGrains(t, dstDB, "id_bob"))
}

func TestTransfersDisabledAndOffline(t *testing.T) {
	overrideDataDirs(t)
	_, srv, cookie := transferSourceFixture(t)

	t.Setenv("TRANSFERS_ENABLED", "false")
	rec := transferRequest(t, srv, http.MethodPost, "/transfers/outgoing",
		transferOutgoingRequest{}, cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/list", nil, nil, strings.Repeat("ab", 32))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: "https://peer.example", Token: strings.Repeat("ab", 32)},
		cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	t.Setenv("TRANSFERS_ENABLED", "true")
	t.Setenv("OFFLINE_MODE", "true")
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: "https://peer.example", Token: strings.Repeat("ab", 32)},
		cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "offline mode")

	// Offline mode does not stop outgoing authorization (it fetches nothing).
	out := createOutgoingTransfer(t, srv, cookie, transferOutgoingRequest{})
	assert.Len(t, out.Token, 64)
}
