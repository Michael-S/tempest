package servermain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// transferTestBackupZip builds a valid Sandstorm-format grain backup zip for
// the transfer mock-source tests.
func transferTestBackupZip(t *testing.T, title, appID string, appVersion uint32, content string) []byte {
	t.Helper()
	framed, err := frameGrainBackupMetadata(restoreMetadata(t, title, appID, appVersion))
	require.NoError(t, err)
	return buildRestoreZip(t,
		zipEntry{name: "metadata", body: framed},
		zipEntry{name: "data/", mode: os.ModeDir | 0755},
		zipEntry{name: "data/file.txt", body: []byte(content)},
	)
}

// TestTransfersShellOutgoingTokenShownOnce covers M17-09 R2/R3 for the
// outgoing side: the bridge returns live policy fields and owned live grains,
// creating a token returns it once, and history/detail never repeat it.
func TestTransfersShellOutgoingTokenShownOnce(t *testing.T) {
	overrideDataDirs(t)
	db, srv, cookie := transferSourceFixture(t)

	// Empty history carries the live policy fields at the top level.
	rec := transferRequest(t, srv, http.MethodGet, "/transfers", nil, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var listed struct {
		Transfers    []transferJSON `json:"transfers"`
		Enabled      bool           `json:"enabled"`
		Offline      bool           `json:"offline"`
		MaxActive    int            `json:"maxActive"`
		AllowPrivate bool           `json:"allowPrivate"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	assert.True(t, listed.Enabled)
	assert.False(t, listed.Offline)
	assert.Equal(t, 1, listed.MaxActive)
	assert.False(t, listed.AllowPrivate)
	assert.Empty(t, listed.Transfers)

	// The outgoing picker lists the caller's owned live grains.
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/outgoing/grains", nil, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var owned struct {
		Grains []transferOwnedGrainJSON `json:"grains"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &owned))
	require.Len(t, owned.Grains, 1)
	assert.Equal(t, "grain123", owned.Grains[0].ID)
	assert.Equal(t, "Alpha", owned.Grains[0].Title)
	assert.Equal(t, "app123", owned.Grains[0].AppID)
	assert.Equal(t, uint32(7), owned.Grains[0].AppVersion)

	// Creating a token returns it in the creation response only.
	out := createOutgoingTransfer(t, srv, cookie, transferOutgoingRequest{GrainIDs: []string{"grain123"}})
	out2 := createOutgoingTransfer(t, srv, cookie, transferOutgoingRequest{})
	assert.NotEqual(t, out.Token, out2.Token, "each creation mints a fresh token")

	rec = transferRequest(t, srv, http.MethodGet, "/transfers", nil, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), out.Token,
		"history must never repeat a token after creation")
	assert.NotContains(t, rec.Body.String(), out2.Token)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	require.Len(t, listed.Transfers, 2)
	for _, tr := range listed.Transfers {
		assert.Equal(t, database.TransferDirectionOutgoing, tr.Direction)
		assert.Equal(t, database.TransferStatusActive, tr.Status)
	}

	// Detail also carries the policy fields and never the token.
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/"+out.ID, nil, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), out.Token)
	var detail struct {
		ID           string `json:"id"`
		Enabled      bool   `json:"enabled"`
		Offline      bool   `json:"offline"`
		MaxActive    int    `json:"maxActive"`
		AllowPrivate bool   `json:"allowPrivate"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Equal(t, out.ID, detail.ID)
	assert.True(t, detail.Enabled)
	assert.Equal(t, 1, detail.MaxActive)

	// The token hash is stored; the plaintext never is.
	tx, err := db.Begin()
	require.NoError(t, err)
	tr, err := tx.TransferByID(out.ID)
	require.NoError(t, err)
	tx.Rollback()
	assert.NotContains(t, string(tr.TokenHash), out.Token)
	assert.Empty(t, tr.TokenSealed)

	// Cancelling an outgoing token changes its status and keeps it out of the
	// token space.
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/outgoing/"+out.ID+"/cancel", nil, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var cancelled transferJSON
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &cancelled))
	assert.Equal(t, database.TransferStatusCancelled, cancelled.Status)
}

// TestTransfersShellIncomingReportsPerGrainFailure covers M17-09 R2/R5: a
// missing app on the destination is a per-grain refusal inside a completed
// transfer, the failed grain carries its reason, retry re-runs only that grain
// with the sealed token and is audited, and non-retryable requests are
// refused.
func TestTransfersShellIncomingReportsPerGrainFailure(t *testing.T) {
	overrideDataDirs(t)
	dstDB, dstSrv, bobCookie := transferDestFixture(t, true) // app123 installed

	goodZip := transferTestBackupZip(t, "Good", "app123", 7, "good")
	missingZip := transferTestBackupZip(t, "Missing", "appMissing", 1, "missing")
	old := transferHTTPTransport
	t.Cleanup(func() { transferHTTPTransport = old })
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/transfers/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"grains": []transferRemoteGrain{
				{ID: "remoteGood", AppID: "app123", AppVersion: 7, Title: "Good", Size: 10},
				{ID: "remoteMissing", AppID: "appMissing", AppVersion: 1, Title: "Missing", Size: 10},
			}})
		case r.URL.Path == "/transfers/backup/remoteGood":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(goodZip)
		case r.URL.Path == "/transfers/backup/remoteMissing":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(missingZip)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	transferHTTPTransport = ts.Client().Transport

	token := strings.Repeat("ab", 32)

	// Preview lists both grains and stores nothing.
	rec := transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: ts.URL, Token: token}, bobCookie, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var preview struct {
		Grains []transferRemoteGrain `json:"grains"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &preview))
	require.Len(t, preview.Grains, 2)

	// Start the transfer with both grains.
	rec = transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: ts.URL, Token: token,
			Grains: []string{"remoteGood", "remoteMissing"}}, bobCookie, "")
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	var created transferJSON
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))

	final := pollTransfer(t, dstSrv, bobCookie, created.ID, func(tr transferJSON) bool {
		return tr.Status == database.TransferStatusCompleted ||
			tr.Status == database.TransferStatusFailed ||
			tr.Status == database.TransferStatusCancelled
	})
	assert.Equal(t, database.TransferStatusCompleted, final.Status,
		"one good grain completes the transfer despite one refusal")
	require.Len(t, final.Grains, 2)
	byID := map[string]transferGrainJSON{}
	for _, g := range final.Grains {
		byID[g.GrainID] = g
	}
	assert.Equal(t, database.TransferGrainDone, byID["remoteGood"].Status)
	assert.NotEmpty(t, byID["remoteGood"].LocalGrainID)
	assert.Equal(t, database.TransferGrainFailed, byID["remoteMissing"].Status)
	assert.Contains(t, byID["remoteMissing"].Reason, "not installed")
	assert.Empty(t, byID["remoteMissing"].LocalGrainID)
	assert.Equal(t, 1, countAccountGrains(t, dstDB, "id_bob"))

	// Retrying a grain that did not fail is refused without changing state.
	rec = transferRequest(t, dstSrv, http.MethodPost,
		"/transfers/incoming/"+created.ID+"/retry",
		transferRetryRequest{GrainIDs: []string{"remoteGood"}}, bobCookie, "")
	assert.Equal(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())

	// Retrying a grain that is not part of the transfer is a bad request.
	rec = transferRequest(t, dstSrv, http.MethodPost,
		"/transfers/incoming/"+created.ID+"/retry",
		transferRetryRequest{GrainIDs: []string{"noSuchGrain"}}, bobCookie, "")
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Retrying the failed grain reuses the sealed token and runs just that
	// grain again; the app is still missing, so it fails per grain again.
	rec = transferRequest(t, dstSrv, http.MethodPost,
		"/transfers/incoming/"+created.ID+"/retry", nil, bobCookie, "")
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	var retried transferDetailResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &retried))
	assert.Equal(t, database.TransferStatusPending, retried.Status)
	for _, g := range retried.Grains {
		if g.GrainID == "remoteGood" {
			assert.Equal(t, database.TransferGrainDone, g.Status,
				"a done grain is not reset by retry")
		}
		if g.GrainID == "remoteMissing" {
			assert.Equal(t, database.TransferGrainPending, g.Status)
		}
	}
	again := pollTransfer(t, dstSrv, bobCookie, created.ID, func(tr transferJSON) bool {
		if tr.Status != database.TransferStatusCompleted {
			return false
		}
		for _, g := range tr.Grains {
			if g.GrainID == "remoteMissing" {
				return g.Status == database.TransferGrainFailed
			}
		}
		return false
	})
	assert.Equal(t, database.TransferStatusCompleted, again.Status)
	assert.Equal(t, 1, countAccountGrains(t, dstDB, "id_bob"),
		"retry must not duplicate the already restored grain")

	// The retry is audited without token material.
	hasRetryAudit := false
	for _, row := range auditRows(t, dstDB) {
		assert.NotContains(t, row.Detail, token)
		assert.NotContains(t, row.Target, token)
		if row.Action == auditActionTransferRetry && row.Target == created.ID {
			hasRetryAudit = true
		}
	}
	assert.True(t, hasRetryAudit, "missing transfer.retry audit row")

	// Another account cannot retry this transfer.
	addTestAccountWithRole(t, dstDB, "id_carol", types.RoleUser, devCred("carol"))
	carolCookie, _ := loginDev(t, dstSrv, "carol", "")
	rec = transferRequest(t, dstSrv, http.MethodPost,
		"/transfers/incoming/"+created.ID+"/retry", nil, carolCookie, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestTransferRetrySucceedsAfterTransientFailure proves retry actually
// completes a previously failed grain when the source recovers.
func TestTransferRetrySucceedsAfterTransientFailure(t *testing.T) {
	overrideDataDirs(t)
	dstDB, dstSrv, bobCookie := transferDestFixture(t, true)
	backupZip := transferTestBackupZip(t, "Recovered", "app123", 7, "recovered")

	var backupCalls int32
	old := transferHTTPTransport
	t.Cleanup(func() { transferHTTPTransport = old })
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/transfers/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"grains": []transferRemoteGrain{
				{ID: "remoteRetry", AppID: "app123", AppVersion: 7, Title: "Recovered", Size: 10},
			}})
		case strings.HasPrefix(r.URL.Path, "/transfers/backup/"):
			if atomic.AddInt32(&backupCalls, 1) == 1 {
				http.Error(w, "temporary failure", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(backupZip)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	transferHTTPTransport = ts.Client().Transport

	rec := transferRequest(t, dstSrv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: ts.URL, Token: strings.Repeat("cd", 32),
			Grains: []string{"remoteRetry"}}, bobCookie, "")
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	var created transferJSON
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))

	failed := pollTransfer(t, dstSrv, bobCookie, created.ID, func(tr transferJSON) bool {
		return tr.Status == database.TransferStatusFailed
	})
	require.Len(t, failed.Grains, 1)
	assert.Equal(t, database.TransferGrainFailed, failed.Grains[0].Status)
	assert.Zero(t, countAccountGrains(t, dstDB, "id_bob"))

	rec = transferRequest(t, dstSrv, http.MethodPost,
		"/transfers/incoming/"+created.ID+"/retry", nil, bobCookie, "")
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())

	done := pollTransfer(t, dstSrv, bobCookie, created.ID, func(tr transferJSON) bool {
		return tr.Status == database.TransferStatusCompleted
	})
	require.Len(t, done.Grains, 1)
	assert.Equal(t, database.TransferGrainDone, done.Grains[0].Status)
	assert.NotEmpty(t, done.Grains[0].LocalGrainID)
	assert.Equal(t, 1, countAccountGrains(t, dstDB, "id_bob"))
}

// TestTransfersDisabledHidesAndRejectsMutations covers M17-09 R5's server
// side: with transfers disabled the policy fields say so, history stays
// readable, and every transfer mutation and the picker are refused.
func TestTransfersDisabledHidesAndRejectsMutations(t *testing.T) {
	overrideDataDirs(t)
	_, srv, cookie := transferSourceFixture(t)

	t.Setenv("TRANSFERS_ENABLED", "false")
	rec := transferRequest(t, srv, http.MethodGet, "/transfers", nil, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var listed struct {
		Transfers []transferJSON `json:"transfers"`
		Enabled   bool           `json:"enabled"`
		Offline   bool           `json:"offline"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	assert.False(t, listed.Enabled, "history stays readable and reports the policy")

	rec = transferRequest(t, srv, http.MethodGet, "/transfers/outgoing/grains", nil, cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "disabled")
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/outgoing",
		transferOutgoingRequest{}, cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/incoming",
		transferIncomingRequest{Source: "https://peer.example", Token: strings.Repeat("ab", 32)},
		cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/incoming/someid/retry",
		nil, cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Offline mode disables incoming pulls and retries but leaves outgoing
	// authorization working.
	t.Setenv("TRANSFERS_ENABLED", "true")
	t.Setenv("OFFLINE_MODE", "true")
	rec = transferRequest(t, srv, http.MethodGet, "/transfers", nil, cookie, "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	assert.True(t, listed.Enabled)
	assert.True(t, listed.Offline)
	rec = transferRequest(t, srv, http.MethodPost, "/transfers/incoming/someid/retry",
		nil, cookie, "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "offline mode")
	out := createOutgoingTransfer(t, srv, cookie, transferOutgoingRequest{})
	assert.Len(t, out.Token, 64)
}

// TestTransfersOwnerCannotTransferSharedGrain covers M17-09 R3 for sharing:
// a shared grain appears neither in the picker nor in a transfer, and is
// refused when explicitly named.
func TestTransfersOwnerCannotTransferSharedGrain(t *testing.T) {
	overrideDataDirs(t)
	db, _ := openTestDBFile(t)
	srv, _ := newTestServer(t, db)
	seedRestoreApp(t, db, 7) // package app123 + id_alice
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	aliceCookie, _ := loginDev(t, srv, "id_alice", "")
	bobCookie, _ := loginDev(t, srv, "bob", "")

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grainAlice", PkgID: "pkg123", OwnerID: "id_alice", Title: "Alice own",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grainBob", PkgID: "pkg123", OwnerID: "id_bob", Title: "Bob shared",
	}))
	require.NoError(t, tx.AccountKeyring("id_alice").AttachGrain("grainBob", []bool{true}))
	require.NoError(t, tx.Commit())

	rec := transferRequest(t, srv, http.MethodGet, "/transfers/outgoing/grains", nil, aliceCookie, "")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var owned struct {
		Grains []transferOwnedGrainJSON `json:"grains"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &owned))
	require.Len(t, owned.Grains, 1)
	assert.Equal(t, "grainAlice", owned.Grains[0].ID,
		"a grain shared to Alice must not be exportable by her")

	rec = transferRequest(t, srv, http.MethodPost, "/transfers/outgoing",
		transferOutgoingRequest{GrainIDs: []string{"grainBob"}}, aliceCookie, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)

	all := createOutgoingTransfer(t, srv, aliceCookie, transferOutgoingRequest{})
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/list", nil, nil, all.Token)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var listed struct {
		Grains []transferListGrainJSON `json:"grains"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	require.Len(t, listed.Grains, 1)
	assert.Equal(t, "grainAlice", listed.Grains[0].ID)

	// Bob's picker shows his own grain; Alice cannot see or cancel his
	// transfer.
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/outgoing/grains", nil, bobCookie, "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &owned))
	require.Len(t, owned.Grains, 1)
	assert.Equal(t, "grainBob", owned.Grains[0].ID)
	bobTransfer := createOutgoingTransfer(t, srv, bobCookie, transferOutgoingRequest{})
	rec = transferRequest(t, srv, http.MethodGet, "/transfers/"+bobTransfer.ID, nil, aliceCookie, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = transferRequest(t, srv, http.MethodPost,
		"/transfers/outgoing/"+bobTransfer.ID+"/cancel", nil, aliceCookie, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestAdminTransferPolicyAudited covers M17-09 R1/R4: the admin page shows
// the live policy, active counts and recent failures without token material,
// saves only changed settings with one transfer.policy audit row each, and
// refuses non-admins and invalid caps.
func TestAdminTransferPolicyAudited(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, devCred("alice"))

	now := time.Now()
	completed := now
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddTransfer(database.Transfer{
		ID: "tOut", Direction: database.TransferDirectionOutgoing,
		AccountID: "id_alice", TokenHash: []byte("tokencanary"),
		Status: database.TransferStatusActive, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	require.NoError(t, tx.AddTransfer(database.Transfer{
		ID: "tIn", Direction: database.TransferDirectionIncoming,
		AccountID: "id_alice", TokenSealed: []byte("sealedcanary"),
		RemoteURL: "https://peer.example",
		Status:    database.TransferStatusRunning, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	require.NoError(t, tx.AddTransfer(database.Transfer{
		ID: "tFail", Direction: database.TransferDirectionIncoming,
		AccountID: "id_alice", RemoteURL: "https://user:secret@source.example",
		Status: database.TransferStatusFailed, Error: "all grains failed",
		CreatedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour), CompletedAt: &completed,
	}))
	require.NoError(t, tx.AddTransferGrain(database.TransferGrain{
		TransferID: "tFail", GrainID: "gbroken", Title: "Broken grain",
		AppID: "appMissing", Status: database.TransferGrainFailed,
		Reason: "appMissing is not installed on this server",
	}))
	require.NoError(t, tx.Commit())

	rec := withCookie(t, srv, "GET", "/admin/transfers", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "Broken grain")
	assert.Contains(t, body, "appMissing is not installed on this server")
	assert.Contains(t, body, "source.example")
	assert.Contains(t, body, "1 outgoing token(s) active, 1 incoming transfer(s) in progress (2 total)")
	assert.Contains(t, body, `value="2147483648"`, "default max bytes is shown")
	for _, secret := range []string{"tokencanary", "sealedcanary", "user:secret", "secret"} {
		assert.NotContains(t, body, secret, "admin transfers page must not expose %q", secret)
	}

	// The admin home page links to the policy page.
	rec = withCookie(t, srv, "GET", "/admin", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "/admin/transfers")

	// Save all five settings (enabled unchecked means false).
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/transfers", url.Values{
		"allow_private": {"true"},
		"max_bytes":     {"1048576"},
		"max_active":    {"3"},
		"allowed_hosts": {"peer.example, other.example:8443"},
	}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	for name, want := range map[string]string{
		"TRANSFERS_ENABLED":       "false",
		"TRANSFERS_ALLOW_PRIVATE": "true",
		"TRANSFERS_MAX_BYTES":     "1048576",
		"TRANSFERS_MAX_ACTIVE":    "3",
		"TRANSFERS_ALLOWED_HOSTS": "peer.example, other.example:8443",
	} {
		got, ok, err := db.SettingValue(name)
		require.NoError(t, err)
		require.True(t, ok, "%s not stored", name)
		assert.Equal(t, want, got, name)
	}

	policyRows := func() []database.AuditEntry {
		var rows []database.AuditEntry
		for _, row := range auditRows(t, db) {
			if row.Action == auditActionTransferPolicy {
				rows = append(rows, row)
			}
		}
		return rows
	}
	rows := policyRows()
	require.Len(t, rows, 5, "one transfer.policy row per changed setting")
	targets := map[string]bool{}
	for _, row := range rows {
		targets[row.Target] = true
		assert.NotEmpty(t, row.Detail)
	}
	for _, name := range []string{
		"TRANSFERS_ENABLED", "TRANSFERS_ALLOW_PRIVATE", "TRANSFERS_MAX_BYTES",
		"TRANSFERS_MAX_ACTIVE", "TRANSFERS_ALLOWED_HOSTS",
	} {
		assert.True(t, targets[name], "missing transfer.policy audit for %s", name)
	}

	// The disabled flag is live: the transfers API reports it immediately.
	rec = withCookie(t, srv, "GET", "/admin/transfers", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `value="1048576"`)
	assert.Contains(t, rec.Body.String(), `value="3"`)

	// Saving the same values again writes no extra audit rows.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/transfers", url.Values{
		"allow_private": {"true"},
		"max_bytes":     {"1048576"},
		"max_active":    {"3"},
		"allowed_hosts": {"peer.example, other.example:8443"},
	}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.Len(t, policyRows(), 5)

	// Invalid caps are refused before any write.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/transfers", url.Values{
		"allow_private": {"true"},
		"max_bytes":     {"0"},
		"max_active":    {"3"},
		"allowed_hosts": {"peer.example, other.example:8443"},
	}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, strings.ToLower(rec.Body.String()), "positive byte count")
	assert.Len(t, policyRows(), 5)

	// A blank cap restores the schema default and is audited as a change.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/transfers", url.Values{
		"allow_private": {"true"},
		"max_bytes":     {"1048576"},
		"max_active":    {""},
		"allowed_hosts": {"peer.example, other.example:8443"},
	}, adminCookie))
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	got, ok, err := db.SettingValue("TRANSFERS_MAX_ACTIVE")
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "1", got, "blank cap restores the schema default")
	assert.Len(t, policyRows(), 6)

	// Non-admins are refused on GET and POST.
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")
	rec = withCookie(t, srv, "GET", "/admin/transfers", userCookie)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = serveHTTP(t, srv, formRequest(t, "/admin/transfers", url.Values{}, userCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)
}
