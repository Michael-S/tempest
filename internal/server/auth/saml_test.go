package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	dsig "github.com/russellhaering/goxmldsig"
)

var (
	samlTestKeyOnce sync.Once
	samlTestKey     *rsa.PrivateKey
	samlTestCert    *x509.Certificate
	samlTestSPKey   *rsa.PrivateKey
	samlTestSPCert  *x509.Certificate
)

func samlTestKeys(t *testing.T) (*rsa.PrivateKey, *x509.Certificate, *rsa.PrivateKey, *x509.Certificate) {
	t.Helper()
	samlTestKeyOnce.Do(func() {
		var err error
		samlTestKey, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		samlTestCert, err = makeSPCertificate(samlTestKey, "idp", time.Now())
		if err != nil {
			panic(err)
		}
		samlTestSPKey, err = rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		samlTestSPCert, err = makeSPCertificate(samlTestSPKey, "sp", time.Now())
		if err != nil {
			panic(err)
		}
	})
	return samlTestKey, samlTestCert, samlTestSPKey, samlTestSPCert
}

type fixedSPMetadata struct {
	md *saml.EntityDescriptor
}

func (f fixedSPMetadata) GetServiceProvider(*http.Request, string) (*saml.EntityDescriptor, error) {
	if f.md == nil {
		return nil, os.ErrNotExist
	}
	return f.md, nil
}

type fixedSessions struct {
	session *saml.Session
}

func (f fixedSessions) GetSession(http.ResponseWriter, *http.Request, *saml.IdpAuthnRequest) *saml.Session {
	return f.session
}

func newSAMLTestIdP(t *testing.T, entityID string, key *rsa.PrivateKey, cert *x509.Certificate, session *saml.Session, spMD *saml.EntityDescriptor) *saml.IdentityProvider {
	t.Helper()
	metaURL, err := url.Parse(entityID)
	if err != nil {
		t.Fatalf("parse idp entity id: %v", err)
	}
	ssoURL, _ := url.Parse("https://idp.example/sso")
	idp := &saml.IdentityProvider{
		Key:                     key,
		Certificate:             cert,
		MetadataURL:             *metaURL,
		SSOURL:                  *ssoURL,
		ServiceProviderProvider: fixedSPMetadata{md: spMD},
		SessionProvider:         fixedSessions{session: session},
	}
	return idp
}

func newSAMLTestProvider(t *testing.T, idpMD *saml.EntityDescriptor, extra func(*SAMLConfig)) *SAMLProvider {
	t.Helper()
	_, _, spKey, spCert := samlTestKeys(t)
	cfg := SAMLConfig{
		BaseURL:     "https://sp.example",
		IDPMetadata: idpMD,
		SPKey:       spKey,
		SPCert:      spCert,
	}
	if extra != nil {
		extra(&cfg)
	}
	p, err := newSAMLProvider(cfg)
	if err != nil {
		t.Fatalf("newSAMLProvider: %v", err)
	}
	return p
}

var samlResponseFormRE = regexp.MustCompile(`name="SAMLResponse"\s+value="([^"]+)"`)

// samlMakeResponse drives a real IdP through ServeSSO for the AuthnRequest the
// provider built, returning the decoded (possibly mutated) Response XML.
func samlMakeResponse(
	t *testing.T,
	p *SAMLProvider,
	idp *saml.IdentityProvider,
	spMD *saml.EntityDescriptor,
	state State,
	mutate func([]byte) []byte,
) []byte {
	t.Helper()
	loginURL, err := p.LoginURL(state)
	if err != nil {
		t.Fatalf("LoginURL: %v", err)
	}
	idp.ServiceProviderProvider = fixedSPMetadata{md: spMD}
	req := httptest.NewRequest(http.MethodGet, loginURL, nil)
	rec := httptest.NewRecorder()
	idp.ServeSSO(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ServeSSO status %d: %s", rec.Code, rec.Body.String())
	}
	m := samlResponseFormRE.FindStringSubmatch(rec.Body.String())
	if len(m) != 2 {
		t.Fatalf("ServeSSO response has no SAMLResponse form input: %s", rec.Body.String())
	}
	raw, err := base64.StdEncoding.DecodeString(html.UnescapeString(m[1]))
	if err != nil {
		t.Fatalf("decode SAMLResponse: %v", err)
	}
	if mutate != nil {
		raw = mutate(raw)
	}
	return raw
}

func samlCallbackRequest(t *testing.T, raw []byte, relayState string) *http.Request {
	t.Helper()
	form := url.Values{}
	form.Set("SAMLResponse", base64.StdEncoding.EncodeToString(raw))
	form.Set("RelayState", relayState)
	req := httptest.NewRequest(http.MethodPost, "https://sp.example/login/saml/callback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = "sp.example"
	return req
}

func samlDefaultSession(now time.Time) *saml.Session {
	return &saml.Session{
		ID:             "sess-1",
		CreateTime:     now,
		ExpireTime:     now.Add(time.Hour),
		Index:          "idx-1",
		NameID:         "alice-subject",
		NameIDFormat:   string(saml.PersistentNameIDFormat),
		UserName:       "alice",
		UserEmail:      "alice@example.com",
		UserCommonName: "Alice Example",
		Groups:         []string{"staff"},
		CustomAttributes: []saml.Attribute{
			{Name: "email", Values: []saml.AttributeValue{{Type: "xs:string", Value: "alice@example.com"}}},
			{Name: "displayName", Values: []saml.AttributeValue{{Type: "xs:string", Value: "Alice Example"}}},
			{Name: "groups", Values: []saml.AttributeValue{{Type: "xs:string", Value: "staff"}, {Type: "xs:string", Value: "admins"}}},
		},
	}
}

func samlTestEnv(t *testing.T) (*SAMLProvider, *saml.IdentityProvider, *saml.EntityDescriptor, *saml.Session) {
	t.Helper()
	idpKey, idpCert, _, _ := samlTestKeys(t)
	session := samlDefaultSession(time.Now())
	p := newSAMLTestProvider(t, nil, func(cfg *SAMLConfig) {
		// Placeholder replaced below once the SP metadata is known; the IdP
		// metadata only needs entity id/SSO/cert, not the SP metadata.
		cfg.IDPMetadata = samlIdPMetadata("https://idp.example/metadata", idpCert)
	})
	spMD := p.serviceProvider(nil).Metadata()
	idp := newSAMLTestIdP(t, "https://idp.example/metadata", idpKey, idpCert, session, spMD)
	// Make sure the provider's IdP metadata is the same document the IdP
	// publishes (not a hand-built copy), so the signing cert and endpoints match.
	md := idp.Metadata()
	p.staticMetadata = md
	return p, idp, spMD, session
}

func samlIdPMetadata(entityID string, cert *x509.Certificate) *saml.EntityDescriptor {
	return &saml.EntityDescriptor{
		EntityID: entityID,
		IDPSSODescriptors: []saml.IDPSSODescriptor{{
			SSODescriptor: saml.SSODescriptor{
				RoleDescriptor: saml.RoleDescriptor{
					ProtocolSupportEnumeration: samlProtocolNamespace,
					KeyDescriptors: []saml.KeyDescriptor{{
						Use: "signing",
						KeyInfo: saml.KeyInfo{X509Data: saml.X509Data{X509Certificates: []saml.X509Certificate{{
							Data: base64.StdEncoding.EncodeToString(cert.Raw),
						}}}},
					}},
				},
			},
			SingleSignOnServices: []saml.Endpoint{
				{Binding: saml.HTTPRedirectBinding, Location: "https://idp.example/sso"},
				{Binding: saml.HTTPPostBinding, Location: "https://idp.example/sso"},
			},
		}},
	}
}

// TestSAMLAuthnRequestSignsAndStoresIdOnce covers M17-03 R2: the AuthnRequest
// carries a Signature/SigAlg query signature, its ID is stored server-side
// keyed by the RelayState, and the callback can consume it exactly once. RED:
// clearing SignatureMethod in serviceProvider drops SigAlg/Signature from the
// redirect URL and makes this test fail.
func TestSAMLAuthnRequestSignsAndStoresIdOnce(t *testing.T) {
	p, _, _, _ := samlTestEnv(t)
	st := State{Value: "relay-value-1"}
	rawURL, err := p.LoginURL(st)
	if err != nil {
		t.Fatalf("LoginURL: %v", err)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse login URL: %v", err)
	}
	q := u.Query()
	if q.Get("SAMLRequest") == "" {
		t.Fatal("login URL has no SAMLRequest")
	}
	if q.Get("RelayState") != st.Value {
		t.Fatalf("RelayState = %q, want state value %q", q.Get("RelayState"), st.Value)
	}
	if q.Get("SigAlg") == "" || q.Get("Signature") == "" {
		t.Fatalf("AuthnRequest redirect is unsigned: SigAlg=%q Signature=%q", q.Get("SigAlg"), q.Get("Signature"))
	}
	if strings.Contains(rawURL, "requestID") || strings.Contains(rawURL, "authn") {
		// not a secret check, just keep the URL readable
	}
	// The request ID was stored once under the RelayState.
	p.reqMu.Lock()
	rec, ok := p.pending[st.Value]
	p.reqMu.Unlock()
	if !ok {
		t.Fatal("LoginURL did not store a pending request ID")
	}
	if rec.requestID == "" {
		t.Fatal("stored request ID is empty")
	}
	// Consuming removes it; a second consume finds nothing (single use).
	if id, ok := p.consumeRequest(st.Value, time.Now()); !ok || id != rec.requestID {
		t.Fatalf("first consume = (%q, %v), want (%q, true)", id, ok, rec.requestID)
	}
	if _, ok := p.consumeRequest(st.Value, time.Now()); ok {
		t.Fatal("second consume succeeded; request ID is not one-time")
	}
}

// TestSAMLRejectsUnsignedAssertionEvenWithSignedResponse covers M17-03 R2 and
// the first Pitfall: an IdP that signs only the Response (ResponseSigning =
// SignResponseOnly) leaves the assertion unsigned; Tempest must reject it
// even though the Response signature verifies. RED: removing the assertion
// Signature check in prevalidateSAMLResponse accepts the response.
func TestSAMLRejectsUnsignedAssertionEvenWithSignedResponse(t *testing.T) {
	p, _, spMD, session := samlTestEnv(t)
	idpKey, idpCert, _, _ := samlTestKeys(t)
	now := time.Now()
	idp := newSAMLTestIdP(t, "https://idp.example/metadata", idpKey, idpCert, session, spMD)
	idp.ResponseSigning = saml.SignResponseOnly
	spNoWant := *spMD
	spNoWant.SPSSODescriptors = append([]saml.SPSSODescriptor(nil), spMD.SPSSODescriptors...)
	no := false
	spNoWant.SPSSODescriptors[0].WantAssertionsSigned = &no

	st := State{Value: "relay-unsigned"}
	raw := samlMakeResponse(t, p, idp, &spNoWant, st, nil)
	if strings.Contains(string(raw), "Signature") && assertionHasSignature(raw) {
		t.Fatal("test fixture unexpectedly signed the assertion")
	}
	if _, err := p.HandleCallback(samlCallbackRequest(t, raw, st.Value), st); err == nil {
		t.Fatalf("unsigned assertion with signed response was accepted (at %v)", now)
	}
}

func assertionHasSignature(raw []byte) bool {
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		return false
	}
	for _, child := range doc.Root().ChildElements() {
		if child.Tag != "Assertion" {
			continue
		}
		for _, ac := range child.ChildElements() {
			if ac.Tag == "Signature" {
				return true
			}
		}
	}
	return false
}

// TestSAMLRejectsWrongDestinationAudienceIssuerAndTimes covers M17-03 R2:
// Destination, Audience, Issuer and time conditions are all enforced. Each
// case builds a real signed response from the fixture IdP and mutates only
// the one field under test (re-signing where the mutation is signed).
func TestSAMLRejectsWrongDestinationAudienceIssuerAndTimes(t *testing.T) {
	idpKey, idpCert, _, _ := samlTestKeys(t)
	session := samlDefaultSession(time.Now())

	t.Run("destination", func(t *testing.T) {
		p, idp, spMD, _ := samlTestEnv(t)
		idp.ResponseSigning = saml.SignAssertionOnly
		st := State{Value: "relay-dest"}
		raw := samlMakeResponse(t, p, idp, spMD, st, func(raw []byte) []byte {
			doc := etree.NewDocument()
			if err := doc.ReadFromBytes(raw); err != nil {
				t.Fatalf("parse response: %v", err)
			}
			doc.Root().CreateAttr("Destination", "https://evil.example/acs")
			out, err := doc.WriteToBytes()
			if err != nil {
				t.Fatalf("write response: %v", err)
			}
			return out
		})
		if _, err := p.HandleCallback(samlCallbackRequest(t, raw, st.Value), st); err == nil {
			t.Error("response with wrong Destination was accepted")
		}
	})

	t.Run("audience", func(t *testing.T) {
		p, idp, spMD, _ := samlTestEnv(t)
		badSP := *spMD
		badSP.EntityID = "https://other-sp.example/metadata"
		st := State{Value: "relay-aud"}
		raw := samlMakeResponse(t, p, idp, &badSP, st, nil)
		if _, err := p.HandleCallback(samlCallbackRequest(t, raw, st.Value), st); err == nil {
			t.Error("assertion with wrong Audience was accepted")
		}
	})

	t.Run("issuer", func(t *testing.T) {
		p, _, spMD, _ := samlTestEnv(t)
		otherIdP := newSAMLTestIdP(t, "https://other-idp.example/metadata", idpKey, idpCert, session, spMD)
		st := State{Value: "relay-iss"}
		raw := samlMakeResponse(t, p, otherIdP, spMD, st, nil)
		if _, err := p.HandleCallback(samlCallbackRequest(t, raw, st.Value), st); err == nil {
			t.Error("assertion with wrong Issuer was accepted")
		}
	})

	t.Run("times", func(t *testing.T) {
		idpKey2, idpCert2, spKey, spCert := samlTestKeys(t)
		for _, tc := range []struct {
			name string
			at   time.Time
		}{
			{"expired", time.Now().Add(-2 * time.Hour)},
			{"not-yet-valid", time.Now().Add(2 * time.Hour)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				clock := dsig.NewFakeClockAt(tc.at)
				p, err := newSAMLProvider(SAMLConfig{
					BaseURL:     "https://sp.example",
					IDPMetadata: samlIdPMetadata("https://idp.example/metadata", idpCert2),
					SPKey:       spKey,
					SPCert:      spCert,
					SPClock:     clock,
				})
				if err != nil {
					t.Fatalf("newSAMLProvider: %v", err)
				}
				sessionAt := samlDefaultSession(tc.at)
				spMD := p.serviceProvider(nil).Metadata()
				idp := newSAMLTestIdP(t, "https://idp.example/metadata", idpKey2, idpCert2, sessionAt, spMD)
				idp.Clock = clock
				st := State{Value: "relay-time-" + tc.name}
				raw := samlMakeResponse(t, p, idp, spMD, st, nil)
				// The callback validates against the server's real clock,
				// not the clock used to issue the request.
				p.cfg.SPClock = nil
				if _, err := p.HandleCallback(samlCallbackRequest(t, raw, st.Value), st); err == nil {
					t.Errorf("%s assertion was accepted", tc.name)
				}
			})
		}
	})
}

// TestSAMLRejectsReplayOfRequestId covers M17-03 R3: the pending request ID
// is consumed before validation and on both failure and success, so replaying
// a captured callback fails even when the SAML response itself is still
// valid. RED: not deleting the pending entry in consumeRequest makes the
// second callback succeed.
func TestSAMLRejectsReplayOfRequestId(t *testing.T) {
	p, idp, spMD, _ := samlTestEnv(t)
	st := State{Value: "relay-replay"}
	raw := samlMakeResponse(t, p, idp, spMD, st, nil)

	// First callback succeeds.
	res, err := p.HandleCallback(samlCallbackRequest(t, raw, st.Value), st)
	if err != nil {
		t.Fatalf("first callback failed: %v", err)
	}
	if res.Credential.Type != "saml" || res.Credential.ScopedID != "https://idp.example/metadata|alice-subject" {
		t.Fatalf("unexpected first result: %+v", res)
	}
	if res.Email != "alice@example.com" || res.DisplayName != "Alice Example" {
		t.Fatalf("unexpected attributes: %+v", res)
	}
	if len(res.Groups) != 2 || res.Groups[0] != "staff" || res.Groups[1] != "admins" {
		t.Fatalf("groups = %v", res.Groups)
	}

	// Replaying the same response with the same state fails.
	if _, err := p.HandleCallback(samlCallbackRequest(t, raw, st.Value), st); err == nil {
		t.Fatal("replayed callback was accepted")
	}

	// A failed callback also consumes its pending request ID: a second
	// attempt with a fresh login carrying a bad response cannot reuse it.
	st2 := State{Value: "relay-replay-fail"}
	badRaw := []byte(`<Response xmlns="urn:oasis:names:tc:SAML:2.0:protocol"></Response>`)
	raw2 := samlMakeResponse(t, p, idp, spMD, st2, nil)
	_ = raw2
	if _, err := p.HandleCallback(samlCallbackRequest(t, badRaw, st2.Value), st2); err == nil {
		t.Fatal("malformed response was accepted")
	}
	if _, ok := p.consumeRequest(st2.Value, time.Now()); ok {
		t.Fatal("failed callback left its pending request ID unconsumed")
	}
}

// TestSAMLInviteFromStateOnly covers M17-03 R3: RelayState is the sealed
// state value only (never the invite token), and IdP-supplied RelayState or
// form fields cannot change the invite; the invite comes only from the
// sealed state cookie. RED: putting st.InviteToken into RelayState or
// reading an "invite" form field changes the result.
func TestSAMLInviteFromStateOnly(t *testing.T) {
	p, idp, spMD, _ := samlTestEnv(t)
	st := State{Value: "relay-invite-state", InviteToken: "secret-invite-token"}
	loginURL, err := p.LoginURL(st)
	if err != nil {
		t.Fatalf("LoginURL: %v", err)
	}
	u, err := url.Parse(loginURL)
	if err != nil {
		t.Fatalf("parse login URL: %v", err)
	}
	if strings.Contains(loginURL, st.InviteToken) {
		t.Fatal("invite token leaked into the SAML redirect URL")
	}
	if got := u.Query().Get("RelayState"); got != st.Value {
		t.Fatalf("RelayState = %q, want sealed state value %q", got, st.Value)
	}

	// Build a fresh response for this state (LoginURL already stored it).
	req := httptest.NewRequest(http.MethodGet, loginURL, nil)
	rec := httptest.NewRecorder()
	idp.ServiceProviderProvider = fixedSPMetadata{md: spMD}
	idp.ServeSSO(rec, req)
	m := samlResponseFormRE.FindStringSubmatch(rec.Body.String())
	if len(m) != 2 {
		t.Fatalf("no SAMLResponse in %s", rec.Body.String())
	}
	raw, err := base64.StdEncoding.DecodeString(html.UnescapeString(m[1]))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	form := url.Values{}
	form.Set("SAMLResponse", base64.StdEncoding.EncodeToString(raw))
	form.Set("RelayState", "attacker-relay")
	form.Set("invite", "attacker-invite")
	callback := httptest.NewRequest(http.MethodPost, "https://sp.example/login/saml/callback", strings.NewReader(form.Encode()))
	callback.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	callback.Host = "sp.example"

	// The provider itself trusts the framework-verified State, so an
	// attacker-supplied form "invite"/RelayState cannot change the invite.
	res, err := p.HandleCallback(callback, st)
	if err != nil {
		t.Fatalf("HandleCallback: %v", err)
	}
	if res.Credential.Type != "saml" {
		t.Fatalf("unexpected credential: %+v", res.Credential)
	}
	// The framework rejects a RelayState that differs from the sealed state.
	if err := CheckState(st, time.Now(), "attacker-relay", time.Now()); !errors.Is(err, ErrStateMismatch) {
		t.Fatalf("CheckState with attacker RelayState = %v, want ErrStateMismatch", err)
	}
	if err := CheckState(st, time.Now(), st.Value, time.Now()); err != nil {
		t.Fatalf("CheckState with sealed RelayState = %v", err)
	}
}

// TestSAMLFactoryDisabledAndWarning covers M17-03 R1/R5's configuration
// behavior: disabled/incomplete settings disable the provider with one
// warning and no audit; enabled but invalid/incomplete settings call the
// audit hook and register nothing.
func TestSAMLFactoryDisabledAndWarning(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		var audited int
		f := SAMLFactory(SAMLOptions{ConfigError: func(string, error) { audited++ }})
		if _, err := f.Build(testSettings{flags: map[string]bool{}}); err == nil {
			t.Fatal("disabled SAML must not build")
		}
		if audited != 0 {
			t.Fatalf("disabled provider audited %d times, want 0", audited)
		}
	})
	t.Run("complete explicit settings", func(t *testing.T) {
		_, idpCert, _, _ := samlTestKeys(t)
		text := map[string]string{
			"BASE_URL":           "https://sp.example",
			"SAML_IDP_ENTITY_ID": "https://idp.example/metadata",
			"SAML_IDP_SSO_URL":   "https://idp.example/sso",
			"SAML_IDP_CERT":      base64.StdEncoding.EncodeToString(idpCert.Raw),
		}
		var audited int
		f := SAMLFactory(SAMLOptions{ConfigError: func(string, error) { audited++ }})
		p, err := f.Build(testSettings{text: text, flags: map[string]bool{"SAML_ENABLED": true}})
		if err != nil {
			t.Fatalf("complete settings failed: %v", err)
		}
		if p.Type() != "saml" {
			t.Fatalf("Type = %q", p.Type())
		}
		if audited != 0 {
			t.Fatalf("complete settings audited %d times", audited)
		}
	})
	t.Run("incomplete settings audited", func(t *testing.T) {
		var stages []string
		f := SAMLFactory(SAMLOptions{ConfigError: func(stage string, err error) { stages = append(stages, stage) }})
		if _, err := f.Build(testSettings{
			text:  map[string]string{"BASE_URL": "https://sp.example"},
			flags: map[string]bool{"SAML_ENABLED": true},
		}); err == nil {
			t.Fatal("incomplete explicit settings must fail")
		}
		if len(stages) != 1 || stages[0] != "config" {
			t.Fatalf("audited stages = %v, want [config]", stages)
		}
	})
}

type testSettings struct {
	text  map[string]string
	flags map[string]bool
}

func (s testSettings) GetString(name string) string {
	if v, ok := s.text[name]; ok {
		return v
	}
	switch name {
	case "SAML_EMAIL_ATTR":
		return "email"
	case "SAML_DISPLAY_NAME_ATTR":
		return "displayName"
	case "SAML_GROUPS_ATTR":
		return "groups"
	}
	return ""
}
func (s testSettings) GetUint16(string) uint16  { return 0 }
func (s testSettings) GetBool(name string) bool { return s.flags[name] }
func (s testSettings) GetInt(string) int        { return 0 }
func (s testSettings) Names() []string          { return nil }
