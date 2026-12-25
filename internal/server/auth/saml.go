package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/beevik/etree"
	"github.com/crewjam/saml"
	"github.com/crewjam/saml/samlsp"
	dsig "github.com/russellhaering/goxmldsig"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/settings"
)

const (
	// samlRequestTTL is how long a pending SAML AuthnRequest ID may be
	// answered before the callback is refused.
	samlRequestTTL = 10 * time.Minute

	// samlMaxPendingRequests bounds the in-memory request-id store. A flood
	// of login starts cannot grow it without bound; the oldest entry is
	// evicted when it is full.
	samlMaxPendingRequests = 4096

	// samlClockSkew is the explicit, bounded leeway for IdP clock skew on
	// NotBefore/NotOnOrAfter and IssueInstant checks.
	samlClockSkew = 2 * time.Minute

	// samlMaxIssueDelay is the longest time between an assertion or response
	// IssueInstant and its receipt.
	samlMaxIssueDelay = 5 * time.Minute

	// samlMetadataTTL caches fetched or read IdP metadata for one hour.
	samlMetadataTTL = time.Hour

	// samlMaxMetadataBytes and samlMaxResponseBytes cap buffered documents.
	samlMaxMetadataBytes = 10 << 20
	samlMaxResponseBytes = 4 << 20

	// samlKeyBits is the SP signing key size. The key is persisted so the
	// SP certificate an IdP imported remains stable across restarts.
	samlKeyBits = 2048

	// samlSPKeyLifetime is the self-signed SP certificate lifetime.
	samlSPKeyLifetime = 10 * 365 * 24 * time.Hour

	samlProtocolNamespace  = "urn:oasis:names:tc:SAML:2.0:protocol"
	samlAssertionNamespace = "urn:oasis:names:tc:SAML:2.0:assertion"
)

// SAMLConfig configures the SAML 2.0 login provider. Metadata, key and
// HTTPClient fields exist so tests can use a local fixture without network
// access; production builds them from settings in SAMLFactory.
type SAMLConfig struct {
	// BaseURL is the externally visible base URL (no trailing slash). It
	// builds the default SP entityID, metadata URL and ACS URL.
	BaseURL string
	// SPEntityID defaults to BaseURL + "/saml/metadata".
	SPEntityID string

	// IdP metadata source: either MetadataURL or MetadataFile, or the
	// explicit EntityID/SSOURL/Cert triple below.
	MetadataURL   string
	MetadataFile  string
	IDPEntityID   string
	IDPSSOURL     string
	IDPCert       string
	IDPMetadata   *saml.EntityDescriptor
	HTTPClient    *http.Client
	MetadataTTL   time.Duration
	ClockSkew     time.Duration
	MaxIssueDelay time.Duration

	// Attribute mapping. Empty names keep the schema defaults.
	NameIDAttr      string
	EmailAttr       string
	DisplayNameAttr string
	GroupsAttr      string

	// SPKey and SPCert may be supplied by tests. Production leaves them nil
	// and passes KeyFile (or lets a provider generate an ephemeral key).
	SPKey   *rsa.PrivateKey
	SPCert  *x509.Certificate
	KeyFile string

	// Now is the clock used for request-id expiry. Nil uses time.Now.
	Now func() time.Time
	// SPClock overrides crewjam/saml's clock for AuthnRequest/response
	// validation and signing times (tests use a fixed clock). Nil uses the
	// real clock.
	SPClock *dsig.Clock

	// ConfigError is called for a configuration or metadata failure (never
	// for a user's rejected response), so the server can audit it. stage is
	// a fixed category such as "config", "metadata_fetch" or "metadata_parse".
	ConfigError func(stage string, err error)
}

// SAMLOptions controls SAMLFactory without changing the Factory signature.
type SAMLOptions struct {
	// ConfigError is called for configuration/metadata failures; the server
	// uses it to write an audit row.
	ConfigError func(stage string, err error)
	// SPKeyFile is the persisted SP signing key/certificate path. Empty means
	// an ephemeral key (tests only).
	SPKeyFile string
}

// SAMLProvider implements Provider, CallbackMethodProvider,
// CallbackStateProvider and MetadataProvider for SP-initiated SAML 2.0.
type SAMLProvider struct {
	cfg SAMLConfig
	// staticMetadata is the explicit-mode IdP metadata, built at
	// construction. Metadata URL/file modes leave it nil and load lazily.
	staticMetadata *saml.EntityDescriptor
	mdEndpoint     string
	acsEndpoint    string
	spEntityID     string

	key  *rsa.PrivateKey
	cert *x509.Certificate

	client *http.Client

	mdMu       sync.Mutex
	cachedMD   *saml.EntityDescriptor
	cachedAt   time.Time
	cachedFrom string

	reqMu   sync.Mutex
	pending map[string]samlPendingRequest
}

type samlPendingRequest struct {
	requestID string
	expires   time.Time
}

// SAMLFactory is the registry entry for the SAML provider. It stays disabled
// until SAML_ENABLED is true and the IdP configuration is complete and valid.
func SAMLFactory(opts SAMLOptions) Factory {
	return Factory{
		Type: string(types.SAMLCredential),
		Build: func(src settings.Source) (Provider, error) {
			if !src.GetBool("SAML_ENABLED") {
				return nil, errors.New("SAML_ENABLED is not enabled")
			}
			fail := func(err error) (Provider, error) {
				if opts.ConfigError != nil {
					opts.ConfigError("config", err)
				}
				return nil, err
			}
			var missing []string
			base := strings.TrimRight(strings.TrimSpace(src.GetString("BASE_URL")), "/")
			if base == "" {
				missing = append(missing, "BASE_URL")
			} else if !validSAMLURL(base) {
				return fail(fmt.Errorf("BASE_URL is not an http(s) URL without credentials"))
			}
			metadataURL := strings.TrimSpace(src.GetString("SAML_IDP_METADATA_URL"))
			metadataFile := strings.TrimSpace(src.GetString("SAML_IDP_METADATA_FILE"))
			idpEntity := strings.TrimSpace(src.GetString("SAML_IDP_ENTITY_ID"))
			idpSSO := strings.TrimSpace(src.GetString("SAML_IDP_SSO_URL"))
			idpCert := strings.TrimSpace(src.GetString("SAML_IDP_CERT"))
			if metadataURL != "" && metadataFile != "" {
				return fail(fmt.Errorf("SAML_IDP_METADATA_URL and SAML_IDP_METADATA_FILE are mutually exclusive"))
			}
			switch {
			case metadataURL != "":
				if !validSAMLURL(metadataURL) {
					return fail(fmt.Errorf("SAML_IDP_METADATA_URL must be an http(s) URL without credentials"))
				}
			case metadataFile != "":
				// Read lazily so a temporarily missing file is a login-time
				// configuration failure rather than a silent startup skip.
			default:
				if idpEntity == "" {
					missing = append(missing, "SAML_IDP_ENTITY_ID")
				}
				if idpSSO == "" {
					missing = append(missing, "SAML_IDP_SSO_URL")
				} else if !validSAMLURL(idpSSO) {
					return fail(fmt.Errorf("SAML_IDP_SSO_URL must be an http(s) URL without credentials"))
				}
				if idpCert == "" {
					missing = append(missing, "SAML_IDP_CERT")
				}
			}
			if len(missing) > 0 {
				return fail(&MissingSettingsError{Names: missing})
			}
			cfg := SAMLConfig{
				BaseURL:         base,
				SPEntityID:      strings.TrimSpace(src.GetString("SAML_SP_ENTITY_ID")),
				MetadataURL:     metadataURL,
				MetadataFile:    metadataFile,
				IDPEntityID:     idpEntity,
				IDPSSOURL:       idpSSO,
				IDPCert:         idpCert,
				NameIDAttr:      strings.TrimSpace(src.GetString("SAML_NAMEID_ATTR")),
				EmailAttr:       strings.TrimSpace(src.GetString("SAML_EMAIL_ATTR")),
				DisplayNameAttr: strings.TrimSpace(src.GetString("SAML_DISPLAY_NAME_ATTR")),
				GroupsAttr:      strings.TrimSpace(src.GetString("SAML_GROUPS_ATTR")),
				KeyFile:         opts.SPKeyFile,
				ConfigError:     opts.ConfigError,
			}
			return newSAMLProvider(cfg)
		},
	}
}

// NewSAMLProvider builds a SAML provider directly (tests and embedders).
func NewSAMLProvider(cfg SAMLConfig) (Provider, error) {
	return newSAMLProvider(cfg)
}

func newSAMLProvider(cfg SAMLConfig) (*SAMLProvider, error) {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if !validSAMLURL(cfg.BaseURL) {
		return nil, fmt.Errorf("SAML: BaseURL must be an http(s) URL without credentials")
	}
	cfg.SPEntityID = strings.TrimSpace(cfg.SPEntityID)
	mdEndpoint := cfg.BaseURL + "/saml/metadata"
	acsEndpoint := cfg.BaseURL + "/login/saml/callback"
	spEntityID := cfg.SPEntityID
	if spEntityID == "" {
		spEntityID = mdEndpoint
	}
	if cfg.NameIDAttr == "" {
		cfg.NameIDAttr = ""
	}
	if cfg.EmailAttr == "" {
		cfg.EmailAttr = "email"
	}
	if cfg.DisplayNameAttr == "" {
		cfg.DisplayNameAttr = "displayName"
	}
	if cfg.GroupsAttr == "" {
		cfg.GroupsAttr = "groups"
	}
	if cfg.MetadataTTL <= 0 {
		cfg.MetadataTTL = samlMetadataTTL
	}
	if cfg.ClockSkew <= 0 {
		cfg.ClockSkew = samlClockSkew
	}
	if cfg.MaxIssueDelay <= 0 {
		cfg.MaxIssueDelay = samlMaxIssueDelay
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	p := &SAMLProvider{
		cfg:         cfg,
		mdEndpoint:  mdEndpoint,
		acsEndpoint: acsEndpoint,
		spEntityID:  spEntityID,
		client:      oidcHTTPClient(cfg.HTTPClient),
		pending:     make(map[string]samlPendingRequest),
	}

	// Resolve the IdP metadata source up front for explicit mode; URL/file
	// modes stay lazy so an unreachable IdP cannot block startup.
	switch {
	case cfg.IDPMetadata != nil:
		if err := validateIDPMetadata(cfg.IDPMetadata, cfg.IDPEntityID); err != nil {
			return nil, err
		}
		p.staticMetadata = cfg.IDPMetadata
	case cfg.MetadataURL == "" && cfg.MetadataFile == "":
		md, err := buildExplicitIDPMetadata(cfg)
		if err != nil {
			return nil, err
		}
		p.staticMetadata = md
	}

	if cfg.SPKey != nil {
		p.key = cfg.SPKey
		p.cert = cfg.SPCert
	} else if cfg.KeyFile != "" {
		key, cert, err := loadOrCreateSPKey(cfg.KeyFile, spEntityID, cfg.Now())
		if err != nil {
			return nil, fmt.Errorf("SAML SP signing key: %w", err)
		}
		p.key, p.cert = key, cert
	} else {
		key, err := rsa.GenerateKey(rand.Reader, samlKeyBits)
		if err != nil {
			return nil, fmt.Errorf("SAML: generating SP key: %w", err)
		}
		p.key = key
	}
	if p.cert == nil {
		cert, err := makeSPCertificate(p.key, spEntityID, cfg.Now())
		if err != nil {
			return nil, err
		}
		p.cert = cert
	}
	if err := checkSPKeyPair(p.key, p.cert); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *SAMLProvider) Type() string { return string(types.SAMLCredential) }

// CallbackMethod makes the framework install POST /login/saml/callback (the
// SAML HTTP-POST binding).
func (p *SAMLProvider) CallbackMethod() string { return http.MethodPost }

// CallbackState reads RelayState, which must equal the sealed state value.
func (p *SAMLProvider) CallbackState(r *http.Request) string {
	if r.Form == nil {
		if err := r.ParseForm(); err != nil {
			return ""
		}
	}
	return r.PostFormValue("RelayState")
}

// MetadataPath is the SP metadata document's root-host path.
func (p *SAMLProvider) MetadataPath() string { return "/saml/metadata" }

// ServeMetadata writes the SP metadata document (no IdP metadata needed).
func (p *SAMLProvider) ServeMetadata(w http.ResponseWriter, _ *http.Request) {
	md := p.serviceProvider(nil).Metadata()
	buf, err := xml.MarshalIndent(md, "", "  ")
	if err != nil {
		http.Error(w, "could not render SAML metadata", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/samlmetadata+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf)
}

func (p *SAMLProvider) now() time.Time { return p.cfg.Now() }

func (p *SAMLProvider) configFailure(stage string, err error) {
	if p.cfg.ConfigError != nil {
		p.cfg.ConfigError(stage, err)
	}
}

// LoginURL builds a signed AuthnRequest (HTTP-Redirect binding), stores its
// ID server-side keyed by the RelayState (the sealed state value), and
// returns the IdP redirect URL.
func (p *SAMLProvider) LoginURL(st State) (string, error) {
	if st.Value == "" {
		return "", errors.New("SAML: empty login state")
	}
	ctx, cancel := context.WithTimeout(context.Background(), oauthHTTPTimeout)
	defer cancel()
	md, err := p.idpMetadata(ctx)
	if err != nil {
		return "", err
	}
	sp := p.serviceProvider(md)
	ssoURL := sp.GetSSOBindingLocation(saml.HTTPRedirectBinding)
	if ssoURL == "" {
		err := errors.New("SAML_IdP metadata has no HTTP-Redirect SingleSignOnService endpoint")
		p.configFailure("metadata", err)
		return "", err
	}
	req, err := sp.MakeAuthenticationRequest(ssoURL, saml.HTTPRedirectBinding, saml.HTTPPostBinding)
	if err != nil {
		return "", fmt.Errorf("SAML: building AuthnRequest: %w", err)
	}
	redirect, err := req.Redirect(st.Value, sp)
	if err != nil {
		return "", fmt.Errorf("SAML: signing AuthnRequest: %w", err)
	}
	p.storeRequest(st.Value, req.ID, p.now())
	return redirect.String(), nil
}

// HandleCallback validates a SAML response. It consumes the pending request
// ID first, before any validation or account side effects, on both success
// and failure, so a replayed response can never be accepted.
func (p *SAMLProvider) HandleCallback(r *http.Request, st State) (Result, error) {
	now := p.now()
	requestID, ok := p.consumeRequest(st.Value, now)
	if !ok {
		return Result{}, providerError("this SAML login request has expired or was already used; start again")
	}
	if err := r.ParseForm(); err != nil {
		return Result{}, &ProviderError{Message: "the login provider sent an invalid response", Cause: err}
	}
	encoded := r.PostFormValue("SAMLResponse")
	if encoded == "" {
		return Result{}, providerError("the login provider sent no SAML response")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return Result{}, &ProviderError{Message: "the login provider sent an invalid response", Cause: err}
	}
	if len(raw) == 0 || len(raw) > samlMaxResponseBytes {
		return Result{}, &ProviderError{Message: "the login provider sent an invalid response", Cause: fmt.Errorf("SAML response size %d out of range", len(raw))}
	}
	md, err := p.idpMetadata(r.Context())
	if err != nil {
		return Result{}, &ProviderError{Message: "SAML login is not configured correctly", Cause: err}
	}
	sp := p.serviceProvider(md)
	if err := prevalidateSAMLResponse(raw, sp); err != nil {
		return Result{}, &ProviderError{Message: "the login provider's response was not accepted", Cause: err}
	}
	assertion, err := sp.ParseResponse(r, []string{requestID})
	if err != nil {
		return Result{}, &ProviderError{Message: "the login provider's response was not accepted", Cause: err}
	}
	if assertion.Signature == nil {
		return Result{}, providerError("the login provider's response contained an unsigned assertion")
	}

	subjectID, err := p.subjectID(assertion)
	if err != nil {
		return Result{}, err
	}
	email := firstAttribute(assertion, p.cfg.EmailAttr)
	if email == "" && assertion.Subject != nil && assertion.Subject.NameID != nil &&
		strings.Contains(strings.ToLower(assertion.Subject.NameID.Format), "emailaddress") {
		email = strings.TrimSpace(assertion.Subject.NameID.Value)
	}
	displayName := firstAttribute(assertion, p.cfg.DisplayNameAttr)
	groups := allAttributes(assertion, p.cfg.GroupsAttr)

	issuer := md.EntityID
	if issuer == "" && assertion.Issuer.Value != "" {
		issuer = assertion.Issuer.Value
	}
	return Result{
		Credential: types.Credential{
			Type:     types.SAMLCredential,
			ScopedID: issuer + "|" + subjectID,
		},
		DisplayName: displayNameOr(displayName, email, "SAML user"),
		Email:       email,
		Groups:      groups,
	}, nil
}

func (p *SAMLProvider) subjectID(assertion *saml.Assertion) (string, error) {
	if p.cfg.NameIDAttr != "" {
		v := firstAttribute(assertion, p.cfg.NameIDAttr)
		if v == "" {
			return "", providerError("the login provider's assertion has no %s attribute", p.cfg.NameIDAttr)
		}
		return v, nil
	}
	if assertion.Subject == nil || assertion.Subject.NameID == nil || strings.TrimSpace(assertion.Subject.NameID.Value) == "" {
		return "", providerError("the login provider's assertion has no subject identifier")
	}
	nid := assertion.Subject.NameID
	if strings.Contains(strings.ToLower(nid.Format), "transient") {
		return "", providerError("the login provider used a transient identifier, which cannot be a stable account key")
	}
	return strings.TrimSpace(nid.Value), nil
}

func (p *SAMLProvider) serviceProvider(md *saml.EntityDescriptor) *saml.ServiceProvider {
	metaURL := mustParseURL(p.mdEndpoint)
	acsURL := mustParseURL(p.acsEndpoint)
	nameIDFormat := saml.PersistentNameIDFormat
	if p.cfg.NameIDAttr != "" {
		nameIDFormat = saml.UnspecifiedNameIDFormat
	}
	return &saml.ServiceProvider{
		EntityID:                         p.spEntityID,
		Key:                              p.key,
		Certificate:                      p.cert,
		KeyOnlySigns:                     true,
		MetadataURL:                      metaURL,
		AcsURL:                           acsURL,
		IDPMetadata:                      md,
		SignatureMethod:                  dsig.RSASHA256SignatureMethod,
		AuthnNameIDFormat:                nameIDFormat,
		SendUnspecifiedNameIDFormat:      nameIDFormat == saml.UnspecifiedNameIDFormat,
		AssertionConsumerServiceBindings: []string{saml.HTTPPostBinding},
		MaxClockSkew:                     p.cfg.ClockSkew,
		MaxIssueDelay:                    p.cfg.MaxIssueDelay,
		RejectSHA1Signatures:             true,
		Clock:                            p.cfg.SPClock,
	}
}

func mustParseURL(raw string) (u url.URL) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return url.URL{}
	}
	return *parsed
}

func (p *SAMLProvider) storeRequest(relayState, requestID string, now time.Time) {
	p.reqMu.Lock()
	defer p.reqMu.Unlock()
	p.sweepRequestsLocked(now)
	if len(p.pending) >= samlMaxPendingRequests {
		// Evict the entry closest to expiry (the oldest, for equal TTLs).
		var oldestKey string
		var oldest time.Time
		for k, rec := range p.pending {
			if oldestKey == "" || rec.expires.Before(oldest) {
				oldestKey, oldest = k, rec.expires
			}
		}
		if oldestKey != "" {
			delete(p.pending, oldestKey)
		}
	}
	p.pending[relayState] = samlPendingRequest{requestID: requestID, expires: now.Add(samlRequestTTL)}
}

func (p *SAMLProvider) consumeRequest(relayState string, now time.Time) (string, bool) {
	p.reqMu.Lock()
	defer p.reqMu.Unlock()
	p.sweepRequestsLocked(now)
	rec, ok := p.pending[relayState]
	if !ok {
		return "", false
	}
	delete(p.pending, relayState)
	if !rec.expires.IsZero() && now.After(rec.expires) {
		return "", false
	}
	return rec.requestID, true
}

func (p *SAMLProvider) sweepRequestsLocked(now time.Time) {
	for k, rec := range p.pending {
		if now.After(rec.expires) {
			delete(p.pending, k)
		}
	}
}

func (p *SAMLProvider) idpMetadata(ctx context.Context) (*saml.EntityDescriptor, error) {
	if p.staticMetadata != nil {
		return p.staticMetadata, nil
	}
	p.mdMu.Lock()
	defer p.mdMu.Unlock()
	now := p.now()
	source := p.cfg.MetadataURL
	if source == "" {
		source = p.cfg.MetadataFile
	}
	if p.cachedMD != nil && p.cachedFrom == source && now.Sub(p.cachedAt) < p.cfg.MetadataTTL {
		return p.cachedMD, nil
	}
	var (
		md  *saml.EntityDescriptor
		err error
	)
	if p.cfg.MetadataURL != "" {
		md, err = p.fetchMetadata(ctx, p.cfg.MetadataURL)
		if err != nil {
			p.configFailure("metadata_fetch", err)
			return nil, err
		}
	} else {
		md, err = p.readMetadataFile(p.cfg.MetadataFile)
		if err != nil {
			p.configFailure("metadata_read", err)
			return nil, err
		}
	}
	if err := validateIDPMetadata(md, p.cfg.IDPEntityID); err != nil {
		p.configFailure("metadata_parse", err)
		return nil, err
	}
	p.cachedMD, p.cachedAt, p.cachedFrom = md, now, source
	return md, nil
}

func (p *SAMLProvider) fetchMetadata(ctx context.Context, rawURL string) (*saml.EntityDescriptor, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("metadata endpoint returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, samlMaxMetadataBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > samlMaxMetadataBytes {
		return nil, fmt.Errorf("metadata document exceeds %d bytes", samlMaxMetadataBytes)
	}
	return parseIDPMetadata(data)
}

func (p *SAMLProvider) readMetadataFile(path string) (*saml.EntityDescriptor, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if fi.Size() > samlMaxMetadataBytes {
		return nil, fmt.Errorf("metadata file exceeds %d bytes", samlMaxMetadataBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseIDPMetadata(data)
}

func parseIDPMetadata(data []byte) (*saml.EntityDescriptor, error) {
	return samlsp.ParseMetadata(data)
}

func validateIDPMetadata(md *saml.EntityDescriptor, wantEntityID string) error {
	if md == nil {
		return errors.New("SAML IdP metadata is empty")
	}
	if md.EntityID == "" {
		return errors.New("SAML IdP metadata has no entityID")
	}
	if wantEntityID != "" && md.EntityID != wantEntityID {
		return fmt.Errorf("SAML IdP metadata entityID %q does not match SAML_IDP_ENTITY_ID", md.EntityID)
	}
	if len(md.IDPSSODescriptors) == 0 {
		return errors.New("SAML IdP metadata has no IDPSSODescriptor")
	}
	hasSSO := false
	hasCert := false
	for _, d := range md.IDPSSODescriptors {
		if len(d.SingleSignOnServices) > 0 {
			hasSSO = true
		}
		for _, k := range d.KeyDescriptors {
			if k.Use == "" || k.Use == "signing" {
				for _, c := range k.KeyInfo.X509Data.X509Certificates {
					if strings.TrimSpace(c.Data) != "" {
						hasCert = true
					}
				}
			}
		}
	}
	if !hasSSO {
		return errors.New("SAML IdP metadata has no SingleSignOnService")
	}
	if !hasCert {
		return errors.New("SAML IdP metadata has no signing certificate")
	}
	return nil
}

func buildExplicitIDPMetadata(cfg SAMLConfig) (*saml.EntityDescriptor, error) {
	if strings.TrimSpace(cfg.IDPEntityID) == "" {
		return nil, fmt.Errorf("SAML_IDP_ENTITY_ID is required")
	}
	if !validSAMLURL(cfg.IDPSSOURL) {
		return nil, fmt.Errorf("SAML_IDP_SSO_URL must be an http(s) URL without credentials")
	}
	cert, err := parseCertificate(cfg.IDPCert)
	if err != nil {
		return nil, fmt.Errorf("SAML_IDP_CERT: %w", err)
	}
	return &saml.EntityDescriptor{
		EntityID: cfg.IDPEntityID,
		IDPSSODescriptors: []saml.IDPSSODescriptor{{
			SSODescriptor: saml.SSODescriptor{
				RoleDescriptor: saml.RoleDescriptor{
					ProtocolSupportEnumeration: samlProtocolNamespace,
					KeyDescriptors: []saml.KeyDescriptor{{
						Use: "signing",
						KeyInfo: saml.KeyInfo{
							X509Data: saml.X509Data{
								X509Certificates: []saml.X509Certificate{{
									Data: base64.StdEncoding.EncodeToString(cert.Raw),
								}},
							},
						},
					}},
				},
			},
			SingleSignOnServices: []saml.Endpoint{
				{Binding: saml.HTTPRedirectBinding, Location: cfg.IDPSSOURL},
				{Binding: saml.HTTPPostBinding, Location: cfg.IDPSSOURL},
			},
		}},
	}, nil
}

func parseCertificate(value string) (*x509.Certificate, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, errors.New("empty certificate")
	}
	if block, _ := pem.Decode([]byte(value)); block != nil {
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("unexpected PEM block %q", block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		return cert, nil
	}
	der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(value), ""))
	if err != nil {
		return nil, fmt.Errorf("not PEM or base64 DER: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return cert, nil
}

func loadOrCreateSPKey(path, entityID string, now time.Time) (*rsa.PrivateKey, *x509.Certificate, error) {
	if data, err := os.ReadFile(path); err == nil {
		key, cert, err := parseSPKeyPEM(data)
		if err != nil {
			return nil, nil, err
		}
		if cert == nil || now.After(cert.NotAfter) || now.Add(24*time.Hour).Before(cert.NotBefore) {
			cert, err = makeSPCertificate(key, entityID, now)
			if err != nil {
				return nil, nil, err
			}
			if err := writeSPKeyPEM(path, key, cert); err != nil {
				return nil, nil, err
			}
		}
		return key, cert, nil
	} else if !os.IsNotExist(err) {
		return nil, nil, err
	}
	key, err := rsa.GenerateKey(rand.Reader, samlKeyBits)
	if err != nil {
		return nil, nil, err
	}
	cert, err := makeSPCertificate(key, entityID, now)
	if err != nil {
		return nil, nil, err
	}
	if err := writeSPKeyPEM(path, key, cert); err != nil {
		return nil, nil, err
	}
	return key, cert, nil
}

func parseSPKeyPEM(data []byte) (*rsa.PrivateKey, *x509.Certificate, error) {
	var key *rsa.PrivateKey
	var cert *x509.Certificate
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			break
		}
		data = rest
		switch block.Type {
		case "RSA PRIVATE KEY":
			parsed, err := x509.ParsePKCS1PrivateKey(block.Bytes)
			if err != nil {
				return nil, nil, err
			}
			key = parsed
		case "PRIVATE KEY":
			parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
			if err != nil {
				return nil, nil, err
			}
			rsaKey, ok := parsed.(*rsa.PrivateKey)
			if !ok {
				return nil, nil, errors.New("SP key is not RSA")
			}
			key = rsaKey
		case "CERTIFICATE":
			parsed, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return nil, nil, err
			}
			cert = parsed
		}
	}
	if key == nil {
		return nil, nil, errors.New("SP key file has no private key")
	}
	return key, cert, nil
}

func writeSPKeyPEM(path string, key *rsa.PrivateKey, cert *x509.Certificate) error {
	var buf strings.Builder
	if err := pem.Encode(&buf, &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}); err != nil {
		return err
	}
	if err := pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".saml-sp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(buf.String()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func makeSPCertificate(key *rsa.PrivateKey, entityID string, now time.Time) (*x509.Certificate, error) {
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Tempest SAML SP"},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(samlSPKeyLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}

func checkSPKeyPair(key *rsa.PrivateKey, cert *x509.Certificate) error {
	pub, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok || pub.N.Cmp(key.N) != 0 || pub.E != key.E {
		return errors.New("SAML SP certificate does not match the signing key")
	}
	return nil
}

func validSAMLURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil
}

// prevalidateSAMLResponse enforces the policy crewjam/saml deliberately does
// not: the Response must name this SP's ACS as Destination, must carry
// exactly one Assertion (no EncryptedAssertion), and that Assertion itself
// must carry a Signature. Rejecting an unsigned assertion even when the
// enclosing Response is signed is R2's requirement; the library would
// otherwise accept it.
func prevalidateSAMLResponse(raw []byte, sp *saml.ServiceProvider) error {
	doc := etree.NewDocument()
	if err := doc.ReadFromBytes(raw); err != nil {
		return fmt.Errorf("SAML response is not well-formed XML: %w", err)
	}
	root := doc.Root()
	if root == nil || root.Tag != "Response" {
		return errors.New("SAML response root element is not Response")
	}
	dest := root.SelectAttrValue("Destination", "")
	if dest == "" || dest != sp.AcsURL.String() {
		return fmt.Errorf("SAML response Destination %q does not match ACS URL %q", dest, sp.AcsURL.String())
	}
	assertions := 0
	encrypted := 0
	for _, child := range root.ChildElements() {
		switch child.Tag {
		case "Assertion":
			assertions++
			signed := false
			for _, ac := range child.ChildElements() {
				if ac.Tag == "Signature" {
					signed = true
					break
				}
			}
			if !signed {
				return errors.New("SAML response contains an unsigned assertion")
			}
		case "EncryptedAssertion":
			encrypted++
		}
	}
	if encrypted != 0 {
		return errors.New("encrypted SAML assertions are not supported")
	}
	if assertions != 1 {
		return fmt.Errorf("SAML response must contain exactly one signed Assertion, got %d", assertions)
	}
	return nil
}

func firstAttribute(assertion *saml.Assertion, name string) string {
	values := allAttributes(assertion, name)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func allAttributes(assertion *saml.Assertion, name string) []string {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	var ret []string
	for _, st := range assertion.AttributeStatements {
		for _, attr := range st.Attributes {
			if attr.Name != name && attr.FriendlyName != name {
				continue
			}
			for _, v := range attr.Values {
				if v.Nil {
					continue
				}
				value := strings.TrimSpace(v.Value)
				if value == "" && v.NameID != nil {
					value = strings.TrimSpace(v.NameID.Value)
				}
				if value != "" {
					ret = append(ret, value)
				}
			}
		}
	}
	return ret
}
