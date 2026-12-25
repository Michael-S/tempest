package servermain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/server/database"
)

// mailboxFixture seeds Alice owning grain123, a second account Bob, and live
// session cookies for both. The mail directory is redirected to a temp tree.
func mailboxFixture(t *testing.T) (srv *server, alice, bob *http.Cookie) {
	t.Helper()
	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	addTestGrain(t, tx, "grain123", "id_alice")
	aliceCred := addTestCredential(t, tx, "id_alice")
	bobCred := addTestCredential(t, tx, "id_bob")
	require.NoError(t, tx.Commit())

	oldMailDir := mailDir
	mailDir = t.TempDir()
	t.Cleanup(func() { mailDir = oldMailDir })

	srv, store := newTestServer(t, db)
	alice = addLiveSession(t, srv, store, aliceCred)
	bob = addLiveSession(t, srv, store, bobCred)
	return srv, alice, bob
}

func mailboxJSONRequest(t *testing.T, srv *server, cookie *http.Cookie, method, path, csrf string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://example.com"+path, nil)
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-Tempest-CSRF", csrf)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestMailboxEndpointsRequireOwnerAndCSRF(t *testing.T) {
	t.Setenv("INBOUND_MAIL_DOMAIN", "mail.example.com")
	srv, alice, bob := mailboxFixture(t)
	csrf := csrfFor(t, srv, alice)

	// GET is owner-only.
	rec := mailboxJSONRequest(t, srv, alice, "GET", "/grain/grain123/mailbox", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var state mailboxResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	assert.True(t, state.Enabled)
	assert.False(t, state.Active)
	assert.Empty(t, state.Address)
	assert.Empty(t, state.Addresses)

	rec = mailboxJSONRequest(t, srv, bob, "GET", "/grain/grain123/mailbox", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Mutations need the CSRF header and ownership.
	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/rotate", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = mailboxJSONRequest(t, srv, bob, "POST", "/grain/grain123/mailbox/rotate", csrfFor(t, srv, bob))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/rotate", csrf)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	require.True(t, state.Active)
	require.Len(t, state.Addresses, 1)
	firstAddress := state.Address
	assert.Len(t, state.Addresses[0].ID, 22)
	assert.Equal(t, state.Addresses[0].ID+"@mail.example.com", firstAddress)

	// Rotating replaces the address; the old one is revoked history.
	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/rotate", csrf)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	assert.True(t, state.Active)
	assert.NotEqual(t, firstAddress, state.Address)
	assert.Len(t, state.Addresses, 2)
	// Newest first: the active row carries rotatedFrom; the old row is revoked.
	assert.Empty(t, state.Addresses[0].RevokedAt)
	assert.NotEmpty(t, state.Addresses[1].RevokedAt)
	assert.Equal(t, state.Addresses[1].ID, state.Addresses[0].RotatedFrom)

	// Disable revokes the active address; enable creates a new one.
	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/disable", csrf)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	assert.False(t, state.Active)
	assert.Empty(t, state.Address)
	// Disabling again is a no-op.
	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/disable", csrf)
	assert.Equal(t, http.StatusOK, rec.Code)

	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/enable", csrf)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	assert.True(t, state.Active)
	assert.Len(t, state.Addresses, 3)
}

func TestMailboxDisabledWhenDomainUnset(t *testing.T) {
	t.Setenv("INBOUND_MAIL_DOMAIN", "")
	t.Setenv("INBOUND_EMAIL_ENABLED", "")
	srv, alice, _ := mailboxFixture(t)
	// Ensure no stored setting overrides the empty env.
	tx, err := srv.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetSetting(database.Setting{Name: "INBOUND_MAIL_DOMAIN", Value: ""}))
	require.NoError(t, tx.SetSetting(database.Setting{Name: "INBOUND_EMAIL_ENABLED", Value: "false"}))
	require.NoError(t, tx.Commit())
	csrf := csrfFor(t, srv, alice)

	rec := mailboxJSONRequest(t, srv, alice, "GET", "/grain/grain123/mailbox", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var state mailboxResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	assert.False(t, state.Enabled)
	assert.Empty(t, state.Address)

	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/rotate", csrf)
	assert.Equal(t, http.StatusConflict, rec.Code)

	// Domain set but INBOUND_EMAIL_ENABLED explicitly false stays disabled.
	tx, err = srv.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetSetting(database.Setting{Name: "INBOUND_MAIL_DOMAIN", Value: "mail.example.com"}))
	require.NoError(t, tx.Commit())
	cfg := srv.inboundMailConfig()
	assert.Equal(t, "mail.example.com", cfg.Domain)
	assert.False(t, cfg.Active(), "explicit false keeps inbound mail off")
}

// TestGrainMailboxOwnerCanRotateDisable covers M17-06 R1/R2 at the server
// seam: the grain owner can rotate (revoking the old address immediately),
// disable and re-enable the address.
func TestGrainMailboxOwnerCanRotateDisable(t *testing.T) {
	t.Setenv("INBOUND_MAIL_DOMAIN", "mail.example.com")
	t.Setenv("INBOUND_EMAIL_ENABLED", "")
	srv, alice, _ := mailboxFixture(t)
	csrf := csrfFor(t, srv, alice)

	rec := mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/rotate", csrf)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var state mailboxResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	require.True(t, state.Active)
	first := state.Address
	require.NotEmpty(t, first)

	store := srv.mailStore()
	cfg := srv.inboundMailConfig()
	_, ok, err := store.ResolveAddress(context.Background(), cfg, first)
	require.NoError(t, err)
	assert.True(t, ok, "the active address resolves")

	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/rotate", csrf)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	require.True(t, state.Active)
	second := state.Address
	require.NotEqual(t, first, second)
	_, ok, err = store.ResolveAddress(context.Background(), cfg, first)
	require.NoError(t, err)
	assert.False(t, ok, "the rotated-away address stops resolving immediately")
	_, ok, err = store.ResolveAddress(context.Background(), cfg, second)
	require.NoError(t, err)
	assert.True(t, ok)

	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/disable", csrf)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	assert.False(t, state.Active)
	assert.Empty(t, state.Address)
	_, ok, err = store.ResolveAddress(context.Background(), cfg, second)
	require.NoError(t, err)
	assert.False(t, ok, "a disabled address stops resolving")

	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/enable", csrf)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &state))
	assert.True(t, state.Active)
	assert.NotEqual(t, second, state.Address)
}

// TestGrainMailboxNonOwnerRefused covers M17-06 R2's default owner-only rule:
// a shared user with a named grant can read the grain's mail list but cannot
// view or mutate its mailbox address.
func TestGrainMailboxNonOwnerRefused(t *testing.T) {
	t.Setenv("INBOUND_MAIL_DOMAIN", "mail.example.com")
	t.Setenv("INBOUND_EMAIL_ENABLED", "")
	srv, _, bob := mailboxFixture(t)
	tx, err := srv.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddGrant(database.Grant{
		GrainID:     "grain123",
		GranteeID:   "id_bob",
		GrantorID:   "id_alice",
		Permissions: []bool{true},
	}))
	require.NoError(t, tx.Commit())

	rec := mailboxJSONRequest(t, srv, bob, "GET", "/grain/grain123/mailbox", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "only the grain owner")
	for _, path := range []string{
		"/grain/grain123/mailbox/rotate",
		"/grain/grain123/mailbox/enable",
		"/grain/grain123/mailbox/disable",
	} {
		rec = mailboxJSONRequest(t, srv, bob, "POST", path, csrfFor(t, srv, bob))
		assert.Equal(t, http.StatusForbidden, rec.Code, "POST %s", path)
	}
}

// TestMailboxMutationRequiresCSRF covers M17-06 R3: mutations without the
// session's CSRF header, or with a different session's token, are refused and
// change nothing.
func TestMailboxMutationRequiresCSRF(t *testing.T) {
	t.Setenv("INBOUND_MAIL_DOMAIN", "mail.example.com")
	t.Setenv("INBOUND_EMAIL_ENABLED", "")
	srv, alice, bob := mailboxFixture(t)
	wrongToken := csrfFor(t, srv, bob)

	rec := mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/rotate", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/enable", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/disable", "")
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = mailboxJSONRequest(t, srv, alice, "POST", "/grain/grain123/mailbox/rotate", wrongToken)
	assert.Equal(t, http.StatusForbidden, rec.Code)

	tx, err := srv.db.Begin()
	require.NoError(t, err)
	mailboxes, err := tx.MailboxesForGrain("grain123")
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Empty(t, mailboxes, "refused mutations must not create an address")
}
