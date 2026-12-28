package servermain

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/auth"
)

var (
	samlIdPCertOnce sync.Once
	samlIdPCert     *x509.Certificate
	samlIdPKey      *rsa.PrivateKey
)

func samlTestIdPCert(t *testing.T) (string, *rsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	samlIdPCertOnce.Do(func() {
		var err error
		samlIdPKey, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		if err != nil {
			panic(err)
		}
		now := time.Now()
		tmpl := &x509.Certificate{
			SerialNumber:          serial,
			Subject:               pkix.Name{CommonName: "Test IdP"},
			NotBefore:             now.Add(-time.Hour),
			NotAfter:              now.Add(24 * time.Hour),
			KeyUsage:              x509.KeyUsageDigitalSignature,
			BasicConstraintsValid: true,
			IsCA:                  true,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &samlIdPKey.PublicKey, samlIdPKey)
		if err != nil {
			panic(err)
		}
		samlIdPCert, err = x509.ParseCertificate(der)
		if err != nil {
			panic(err)
		}
	})
	return base64.StdEncoding.EncodeToString(samlIdPCert.Raw), samlIdPKey, samlIdPCert
}

func setupSAMLTestProvider(t *testing.T, srv *server) {
	t.Helper()
	cert, _, _ := samlTestIdPCert(t)
	t.Setenv("SAML_ENABLED", "true")
	t.Setenv("BASE_URL", "http://example.com")
	t.Setenv("SAML_IDP_METADATA_URL", "")
	t.Setenv("SAML_IDP_METADATA_FILE", "")
	t.Setenv("SAML_IDP_ENTITY_ID", "https://idp.example/metadata")
	t.Setenv("SAML_IDP_SSO_URL", "https://idp.example/sso")
	t.Setenv("SAML_IDP_CERT", cert)
	t.Setenv("SAML_SP_ENTITY_ID", "")
	t.Setenv("SAML_NAMEID_ATTR", "")
	t.Setenv("SAML_EMAIL_ATTR", "email")
	t.Setenv("SAML_DISPLAY_NAME_ATTR", "displayName")
	t.Setenv("SAML_GROUPS_ATTR", "groups")
	oldKeyFile := samlSPKeyFile
	samlSPKeyFile = filepath.Join(t.TempDir(), "saml-sp.key")
	t.Cleanup(func() { samlSPKeyFile = oldKeyFile })
	srv.loadLoginProviders(slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, ok := srv.authRegistry.Get(string(types.SAMLCredential))
	require.True(t, ok, "SAML enabled with valid explicit settings must register the provider")
}

// TestSAMLMetadataRouteRootHostOnly covers M17-03 R2/R6: the SP metadata is
// served at /saml/metadata only on the root host, names the ACS callback and
// default SP entity id, and the provider button appears on the signup page.
func TestSAMLMetadataRouteRootHostOnly(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	setupSAMLTestProvider(t, srv)

	rec := withCookie(t, srv, "GET", "/saml/metadata", nil)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Type"), "samlmetadata")
	body := rec.Body.String()
	assert.Contains(t, body, `entityID="http://example.com/saml/metadata"`)
	assert.Contains(t, body, `Location="http://example.com/login/saml/callback"`)
	assert.Contains(t, body, "WantAssertionsSigned")

	// Another host, including an app subdomain and a foreign host, must not
	// serve the platform's SP metadata.
	for _, host := range []string{"ui-abc123.example.com", "evil.example"} {
		req := httptest.NewRequest("GET", "http://"+host+"/saml/metadata", nil)
		req.Host = host
		got := serveHTTP(t, srv, req)
		assert.NotEqual(t, http.StatusOK, got.Code, "host %s must not serve metadata", host)
		assert.NotContains(t, got.Body.String(), "EntityDescriptor")
	}

	// The login route starts a signed redirect, and the signup page lists
	// the provider button.
	rec = withCookie(t, srv, "GET", "/login/saml", nil)
	require.Equal(t, http.StatusFound, rec.Code, "body: %s", rec.Body.String())
	loc := rec.Header().Get("Location")
	assert.True(t, strings.HasPrefix(loc, "https://idp.example/sso?"), "Location = %q", loc)
	assert.Contains(t, loc, "SAMLRequest=")
	assert.Contains(t, loc, "Signature=")

	token := createInviteForTest(t, db, types.RoleUser, time.Time{})
	signup := withCookie(t, srv, "GET", "/signup/"+token, nil)
	require.Equal(t, http.StatusOK, signup.Code)
	assert.Contains(t, signup.Body.String(), "Continue with SAML")
	assert.Contains(t, signup.Body.String(), `href="/login/saml?invite=`+token+`"`)
}

// TestSAMLConfigFailureAudited covers M17-03 R5: an enabled but incomplete
// SAML configuration registers no provider and writes one saml.config audit
// row (with a fixed stage, never a certificate or private key).
func TestSAMLConfigFailureAudited(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Setenv("SAML_ENABLED", "true")
	t.Setenv("BASE_URL", "http://example.com")
	t.Setenv("SAML_IDP_METADATA_URL", "")
	t.Setenv("SAML_IDP_METADATA_FILE", "")
	t.Setenv("SAML_IDP_ENTITY_ID", "")
	t.Setenv("SAML_IDP_SSO_URL", "")
	t.Setenv("SAML_IDP_CERT", "")
	oldKeyFile := samlSPKeyFile
	samlSPKeyFile = filepath.Join(t.TempDir(), "saml-sp.key")
	t.Cleanup(func() { samlSPKeyFile = oldKeyFile })

	srv.loadLoginProviders(slog.New(slog.NewTextHandler(io.Discard, nil)))
	_, ok := srv.authRegistry.Get(string(types.SAMLCredential))
	assert.False(t, ok, "incomplete SAML settings must register no provider")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	rows, err := tx.ListAudit(50)
	require.NoError(t, err)
	found := false
	for _, row := range rows {
		if row.Action == auditActionSAMLConfig {
			found = true
			assert.Equal(t, "saml", row.Target)
			assert.Contains(t, row.Detail, "config")
			assert.NotContains(t, row.Detail, "PRIVATE KEY")
			assert.NotContains(t, row.Detail, "CERTIFICATE")
		}
	}
	assert.True(t, found, "a SAML configuration failure must write a saml.config audit row")
}

// TestSAMLRoleMappingAndNoAutoAdmin covers M17-03 R4/R5: SAML groups use the
// shared groupRoleMap table and the same role-refresh path as LDAP; an
// unconfirmed admin mapping cannot make anyone an admin, and confirming it
// grants admin on the next login with a saml.role audit row.
func TestSAMLRoleMappingAndNoAutoAdmin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	tx, err := db.Begin()
	require.NoError(t, err)
	_, err = tx.AddGroupRoleMapping("staff", types.RoleUser)
	require.NoError(t, err)
	_, err = tx.AddGroupRoleMapping("admins", types.RoleAdmin)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	cred := types.Credential{
		Type:     types.SAMLCredential,
		ScopedID: "https://idp.example/metadata|alice-subject",
	}
	res := auth.Result{
		Credential:  cred,
		DisplayName: "Alice Example",
		Email:       "alice@example.com",
		Groups:      []string{"staff", "admins"},
	}
	req := httptest.NewRequest("POST", "http://example.com/login/saml/callback", nil)
	_, _, _, err = srv.completeLogin(req, res, "")
	require.NoError(t, err)

	tx, err = db.Begin()
	require.NoError(t, err)
	accountID, err := tx.CredentialAccountID(cred)
	require.NoError(t, err)
	require.NotEmpty(t, accountID)
	role, err := tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role,
		"an unconfirmed admin mapping must not grant admin; the confirmed user mapping applies")
	require.NoError(t, tx.Rollback())

	// Confirm the admin mapping like /admin/ldap does, then log in again.
	tx, err = db.Begin()
	require.NoError(t, err)
	_, err = tx.ConfirmGroupRoleMapping("admins", types.RoleAdmin, "id_admin", time.Now())
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	_, _, _, err = srv.completeLogin(req, res, "")
	require.NoError(t, err)

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	role, err = tx.AccountRole(accountID)
	require.NoError(t, err)
	assert.Equal(t, types.RoleAdmin, role, "confirmed admin mapping must raise the role on next login")
	rows, err := tx.ListAudit(50)
	require.NoError(t, err)
	found := false
	for _, row := range rows {
		if row.Action == auditActionSAMLRole && row.Target == string(accountID) &&
			strings.Contains(row.Detail, "to=admin") {
			found = true
		}
	}
	assert.True(t, found, "SAML role changes must write a saml.role audit row")
}

// TestSAMLLegacyBareCredentialLogin covers the M7-05a parity fallback: a
// credential imported from Sandstorm's services.saml.id has no issuer prefix,
// so the issuer-scoped SAML login falls back to the bare NameID credential.
func TestSAMLLegacyBareCredentialLogin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	tx, err := db.Begin()
	require.NoError(t, err)
	profile, err := profileForLogin("Alice", "alice@example.com")
	require.NoError(t, err)
	accountID, err := createAccount(tx, types.RoleUser, profile, types.Credential{
		Type:     types.SAMLCredential,
		ScopedID: "alice-subject",
	})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	res := auth.Result{
		Credential: types.Credential{
			Type:     types.SAMLCredential,
			ScopedID: "https://idp.example/metadata|alice-subject",
		},
		DisplayName: "Alice",
		Email:       "alice@example.com",
		Groups:      []string{"staff"},
	}
	req := httptest.NewRequest("POST", "http://example.com/login/saml/callback", nil)
	_, _, _, err = srv.completeLogin(req, res, "")
	require.NoError(t, err)

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	got, err := tx.CredentialAccountID(types.Credential{
		Type:     types.SAMLCredential,
		ScopedID: "alice-subject",
	})
	require.NoError(t, err)
	assert.Equal(t, string(accountID), string(got), "legacy bare credential must resolve to its account")
}
