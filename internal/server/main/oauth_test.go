package servermain

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/auth"
	"zenhack.net/go/tempest/internal/server/database"
)

// mainGoogleClientID is the client id every test provider below uses; the ID
// tokens are stamped with it.
const mainGoogleClientID = "test-client-id"

// googleTestIDToken builds a JWT whose payload holds claims. The signature is
// a placeholder: the provider trusts the token because it came from the token
// endpoint over TLS, not because it verified a signature.
func googleTestIDToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	body, err := json.Marshal(claims)
	require.NoError(t, err)
	return header + "." + base64.RawURLEncoding.EncodeToString(body) + ".sig"
}

func googleClaimsFor(email, sub string) map[string]any {
	return map[string]any{
		"iss":            "https://accounts.google.com",
		"aud":            mainGoogleClientID,
		"exp":            time.Now().Add(5 * time.Minute).Unix(),
		"sub":            sub,
		"email":          email,
		"email_verified": true,
		"name":           "Alice Example",
	}
}

// googleProviderForServer drives the real Google provider against an httptest
// token endpoint, so a test exercises the provider and the account rules
// together.
func googleProviderForServer(t *testing.T, claims map[string]any) auth.Provider {
	t.Helper()
	idToken := googleTestIDToken(t, claims)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"id_token": idToken})
	}))
	t.Cleanup(srv.Close)
	return auth.NewGoogleProvider(auth.GoogleConfig{
		ClientID:     mainGoogleClientID,
		ClientSecret: "test-secret",
		RedirectURL:  "http://example.com/login/google/callback",
		AuthURL:      srv.URL + "/auth",
		TokenURL:     srv.URL + "/token",
		HTTPClient:   srv.Client(),
	})
}

// googleCallback completes a started Google login: it posts the callback with
// the sealed state cookie and a code.
func googleCallback(t *testing.T, srv *server, p auth.Provider) *httptest.ResponseRecorder {
	t.Helper()
	cookie, st := beginFakeAuth(t, srv, p, "")
	req := httptest.NewRequest(http.MethodGet,
		"http://example.com/login/google/callback?state="+url.QueryEscape(st.Value)+"&code=the-code", nil)
	req.Host = "example.com"
	req.AddCookie(cookie)
	return serveHTTP(t, srv, req)
}

// TestGoogleCallbackNewUserCreatesVisitor covers the provider end to end: a
// first login with no matching account creates a visitor with the provider's
// display name and a handle derived from the email (R5).
func TestGoogleCallbackNewUserCreatesVisitor(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	p := googleProviderForServer(t, googleClaimsFor("alice@example.com", "sub-alice"))
	srv.authRegistry.Register(p)

	rec := googleCallback(t, srv, p)
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	require.NotNil(t, sessionCookie(t, rec))

	cred := types.Credential{Type: types.GoogleCredential, ScopedID: "sub-alice"}
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(cred)
	require.NoError(t, err)
	require.NotEmpty(t, accountID, "the login must link the google credential")

	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleVisitor, role, "a bare provider login is a visitor")

	profile, err := tx.AccountProfile(accountID)
	require.NoError(t, err)
	nameField, err := profile.DisplayName()
	require.NoError(t, err)
	name, err := nameField.DefaultText()
	require.NoError(t, err)
	assert.Equal(t, "Alice Example", name, "the display name comes from the provider")

	handle, err := profile.PreferredHandle()
	require.NoError(t, err)
	assert.Equal(t, "alice", handle, "the handle is derived from the email local part")
}

// TestGoogleCallbackLinksByVerifiedEmail covers the verified-email rule: a
// first login whose address matches exactly one account links the credential
// to it and keeps the account's role and profile.
func TestGoogleCallbackLinksByVerifiedEmail(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	emailCred := types.Credential{Type: types.EmailCredential, ScopedID: "alice@example.com"}
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, emailCred)

	p := googleProviderForServer(t, googleClaimsFor("alice@example.com", "sub-alice"))
	srv.authRegistry.Register(p)

	rec := googleCallback(t, srv, p)
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())
	require.NotNil(t, sessionCookie(t, rec))

	cred := types.Credential{Type: types.GoogleCredential, ScopedID: "sub-alice"}
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(cred)
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_alice"), accountID,
		"a verified email match must link to the existing account")
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role, "linking must not change the role")
}

// TestGoogleCallbackExistingScopedId: a returning user goes straight to the
// account the credential is already linked to.
func TestGoogleCallbackExistingScopedId(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	cred := types.Credential{Type: types.GoogleCredential, ScopedID: "sub-alice"}
	// The email on the account is deliberately different from the ID token's:
	// an existing scoped id must win over an email match.
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser,
		types.Credential{Type: types.EmailCredential, ScopedID: "other@example.com"})
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID:  "id_alice",
		Login:      true,
		Credential: cred,
	}))
	require.NoError(t, tx.Commit())

	p := googleProviderForServer(t, googleClaimsFor("alice@example.com", "sub-alice"))
	srv.authRegistry.Register(p)

	rec := googleCallback(t, srv, p)
	require.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	accountID, err := tx.CredentialAccountID(cred)
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_alice"), accountID)
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role)
}

// TestSignupPageOffersConfiguredProviders: the invite page starts a provider
// flow with the token carried into the state cookie (M3-05's extension of the
// M3-02 signup page). With no provider configured, no button is rendered.
func TestSignupPageOffersConfiguredProviders(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	token := createInviteForTest(t, db, types.RoleUser, time.Time{})

	rec := withCookie(t, srv, "GET", "/signup/"+token, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "Continue with",
		"no provider is configured, so no button may be offered")

	srv.authRegistry.Register(googleProviderForServer(t, googleClaimsFor("a@example.com", "s")))

	rec = withCookie(t, srv, "GET", "/signup/"+token, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Continue with Google")
	assert.Contains(t, body, `href="/login/google?invite=`+token+`"`,
		"the invite token must ride into the provider flow")
}
