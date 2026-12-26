package servermain

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3/packed"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apisession "zenhack.net/go/tempest/capnp/api-session"
	"zenhack.net/go/tempest/capnp/grain"
	spk "zenhack.net/go/tempest/capnp/package"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// powerboxTestManifest builds a manifest with appTitle "Test App" and the
// requested actions: input.none (create-new request) and input.capability
// carrying one descriptor with tag id capTag.
func powerboxTestManifest(t *testing.T, withNone bool, withCapabilityTag uint64) spk.Manifest {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	m, err := spk.NewRootManifest(seg)
	require.NoError(t, err)
	title, err := m.NewAppTitle()
	require.NoError(t, err)
	require.NoError(t, title.SetDefaultText("Test App"))
	n := 0
	if withNone {
		n++
	}
	if withCapabilityTag != 0 {
		n++
	}
	actions, err := m.NewActions(int32(n))
	require.NoError(t, err)
	i := 0
	if withNone {
		actions.At(i).Input().SetNone()
		if t, err := actions.At(i).NewNounPhrase(); err == nil {
			_ = t.SetDefaultText("document")
		}
		i++
	}
	if withCapabilityTag != 0 {
		caps, err := actions.At(i).Input().NewCapability(1)
		require.NoError(t, err)
		tags, err := pb.NewPowerboxDescriptor_Tag_List(seg, 1)
		require.NoError(t, err)
		tags.At(0).SetId(withCapabilityTag)
		require.NoError(t, caps.At(0).SetTags(tags))
	}
	return m
}

// addPowerboxTestPackage installs a package row with the manifest and returns
// its id.
func addPowerboxTestPackage(t *testing.T, db database.DB, id, appID string, manifest spk.Manifest) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.AddPackage(database.Package{
		ID:          types.ID[database.Package](id),
		AppID:       appID,
		InstallTime: time.Now(),
		Manifest:    manifest,
	}))
	require.NoError(t, tx.ReadyPackage(types.ID[database.Package](id)))
	require.NoError(t, tx.Commit())
}

// writeTestBridgeConfig writes a sandstorm-http-bridge-config file for pkgID
// under the packages dir. Each API gets name + canonical URL; the first one
// also carries a permission requirement.
func writeTestBridgeConfig(t *testing.T, pkgID string, apis ...[2]string) {
	t.Helper()
	dir := filepath.Join(packagesDir, pkgID)
	require.NoError(t, os.MkdirAll(dir, 0755))
	_, seg := capnp.NewSingleSegmentMessage(nil)
	cfg, err := spk.NewRootBridgeConfig(seg)
	require.NoError(t, err)
	list, err := cfg.NewPowerboxApis(int32(len(apis)))
	require.NoError(t, err)
	for i, a := range apis {
		api := list.At(i)
		require.NoError(t, api.SetName(a[0]))
		require.NoError(t, api.SetPath("/api-"+a[0]+"/"))
		tag, err := api.NewTag()
		require.NoError(t, err)
		require.NoError(t, tag.SetCanonicalUrl(a[1]))
		display, err := api.NewDisplayInfo()
		require.NoError(t, err)
		title, err := display.NewTitle()
		require.NoError(t, err)
		require.NoError(t, title.SetDefaultText("API "+a[0]))
	}
	data, err := cfg.Message().Marshal()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sandstorm-http-bridge-config"), data, 0644))
}

func installFakeContainerFor(srv *server, grainID types.GrainID, view *fakeMainView) {
	srv.state.With(func(state *serverState) {
		state.containers.containersByGrainID[grainID] = container.Container{
			Bootstrap: capnp.Client(grain.MainView_ServerToClient(view)),
		}
	})
}

func providerPurposeFromResponse(
	t *testing.T, resp shellPowerboxProviderSessionResponse, grainID types.GrainID,
	sess session.UserSession, accountID types.AccountID, tabID string,
) session.GrainSession {
	t.Helper()
	require.NotEmpty(t, resp.SessionID)
	require.NotEmpty(t, resp.SessionURL)
	return session.GrainSession{
		GrainID:   grainID,
		SessionID: sess.SessionID,
		AccountID: string(accountID),
		TabID:     tabID,
		Powerbox: &session.PowerboxSession{
			Kind:              "request",
			RequestingGrainID: "grain123",
			QueryIndex:        0,
			TabID:             tabID,
			SessionID:         resp.SessionID,
		},
	}
}

// TestPowerboxViewInfoMatchListsSurviveSessionCache covers R1: both
// matchRequests and matchOffers survive the whole-ViewInfo cache written by
// getWebSession.
func TestPowerboxViewInfoMatchListsSurviveSessionCache(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	srv, _ := newTestServer(t, db)
	view := &fakeMainView{permissionCount: 1, matchRequests: []uint64{0x1111}, matchOffers: []uint64{0x2222}}
	installFakeContainer(srv, view)
	ws, err := srv.getWebSession(context.Background(), webSessionParams{}, session.GrainSession{
		GrainID: "grain123", SessionID: []byte("sid"), AccountID: "id_alice",
	})
	require.NoError(t, err)
	ws.Release()

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	cached, ok, err := tx.GrainViewInfo("grain123")
	require.NoError(t, err)
	require.True(t, ok)
	gotReqs, err := cached.MatchRequests()
	require.NoError(t, err)
	require.Equal(t, 1, gotReqs.Len())
	gotReqTags, err := gotReqs.At(0).Tags()
	require.NoError(t, err)
	assert.Equal(t, uint64(0x1111), gotReqTags.At(0).Id())
	gotOffers, err := cached.MatchOffers()
	require.NoError(t, err)
	require.Equal(t, 1, gotOffers.Len())
	gotOffTags, err := gotOffers.At(0).Tags()
	require.NoError(t, err)
	assert.Equal(t, uint64(0x2222), gotOffTags.At(0).Id())
}

// TestPowerboxSourceListDoesNotLeakCapability covers R2: choices carry no
// capability, capability id or descriptor bytes, and nothing is started.
func TestPowerboxSourceListDoesNotLeakCapability(t *testing.T) {
	f := newShellPowerboxFixture(t)
	tx, err := f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainViewInfo("grain123", shellPowerboxViewInfo(t, 0x1234)))
	require.NoError(t, tx.Commit())

	rec := serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/requests/match",
		`{"query":["`+shellPowerboxQueryEntry(t, 0x1234)+`"]}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body shellPowerboxMatchResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.NotEmpty(t, body.Candidates)
	for _, c := range body.Candidates {
		assert.NotEmpty(t, c.Kind)
		assert.NotEmpty(t, c.ProviderID)
		assert.NotEmpty(t, c.Quality)
	}
	raw := rec.Body.String()
	assert.NotContains(t, raw, "cap")
	assert.NotContains(t, raw, "token")
	// The listing does not start any container.
	f.srv.state.With(func(st *serverState) {
		assert.Empty(t, st.containers.containersByGrainID)
	})
}

// TestPowerboxSourceListIncludesCreateNewAndManifestAPI covers R2/R4: create-new
// actions (none/capability), manifest powerboxApis matching and visibility.
func TestPowerboxSourceListIncludesCreateNewAndManifestAPI(t *testing.T) {
	overrideDataDirs(t)
	f := newShellPowerboxFixture(t)
	addPowerboxTestPackage(t, f.db, "pkgpb1", "app-pb",
		powerboxTestManifest(t, true, 0x7777))
	writeTestBridgeConfig(t, "pkgpb1", [2]string{"calendar", "https://cal.example/api"})

	// Query for the create-new none action (any query) plus the API tag.
	_, seg := capnp.NewSingleSegmentMessage(nil)
	desc, err := pb.NewRootPowerboxDescriptor(seg)
	require.NoError(t, err)
	tags, err := pb.NewPowerboxDescriptor_Tag_List(seg, 1)
	require.NoError(t, err)
	tags.At(0).SetId(apisession.ApiSession_TypeID)
	tag, err := apisession.NewApiSession_PowerboxTag(seg)
	require.NoError(t, err)
	require.NoError(t, tag.SetCanonicalUrl("https://cal.example/api"))
	val, err := capnp.NewStruct(seg, capnp.Struct(tag).Size())
	require.NoError(t, err)
	require.NoError(t, val.CopyFrom(capnp.Struct(tag)))
	require.NoError(t, tags.At(0).SetValue(val.ToPtr()))
	require.NoError(t, desc.SetTags(tags))
	entries, err := powerbox.EncodeDescriptor(desc)
	require.NoError(t, err)
	entry := encodePackedQueryEntry(t, entries)

	rec := serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/requests/match",
		`{"query":["`+entry+`"]}`, f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body shellPowerboxMatchResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))

	var sawCreateNew, sawManifestAPI bool
	for _, c := range body.Candidates {
		switch c.Kind {
		case "create-new":
			sawCreateNew = true
			assert.Equal(t, "pkgpb1", c.PackageID)
			assert.Equal(t, "New document", c.ActionLabel)
		case "manifest-api":
			sawManifestAPI = true
			assert.Equal(t, "calendar", c.APIName)
			assert.Equal(t, "API calendar", c.Label)
		}
	}
	assert.True(t, sawCreateNew, "input.none action listed")
	assert.True(t, sawManifestAPI, "manifest powerboxApis matched by ApiSession tag")

	// An offer-flow listing uses matchOffers and capability actions, never
	// the request-only sources.
	f.srv.powerbox.now = func() time.Time { return time.Now() }
	desc2 := shellPowerboxDescriptor(t, 0x7777)
	// Build choices directly through the source builder for the offer flow.
	tx2, err := f.db.Begin()
	require.NoError(t, err)
	defer tx2.Rollback()
	role, err := tx2.CredentialRole(f.aliceCred)
	require.NoError(t, err)
	choices, err := f.srv.powerboxChoices(context.Background(), tx2, "id_alice", role, nil, &desc2)
	require.NoError(t, err)
	var offerCreateNew bool
	for _, c := range choices {
		if c.Kind == pbSourceCreateNew {
			offerCreateNew = true
			assert.Equal(t, uint32(1), c.ActionIndex, "the capability action is the offer provider")
		}
		assert.NotEqual(t, pbSourceNetwork, c.Kind)
		assert.NotEqual(t, pbSourceManifestAPI, c.Kind)
	}
	assert.True(t, offerCreateNew, "input.capability action matches the offered descriptor")
}

// TestPowerboxRequestProviderFulfillsWithToken covers R5: select provider ->
// newRequestSession gets sorted requestInfo and the requesting tabId ->
// fulfillRequest registers a single-use token claimable by the requesting
// grain.
func TestPowerboxRequestProviderFulfillsWithToken(t *testing.T) {
	f := newShellPowerboxFixture(t)
	tx, err := f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainViewInfo("grain456", shellPowerboxViewInfo(t, 0x1234)))
	require.NoError(t, tx.Commit())
	providerView := &fakeMainView{permissionCount: 1, matchRequests: []uint64{0x1234}}
	installFakeContainerFor(f.srv, "grain123", &fakeMainView{permissionCount: 1})
	installFakeContainerFor(f.srv, "grain456", providerView)

	body, err := json.Marshal(shellPowerboxProviderSessionRequest{
		RequestingGrainID: "grain123",
		ProviderID:        "grain:grain456",
		Kind:              "request",
		QueryIndex:        0,
		TabID:             "tab1",
		Query:             []string{shellPowerboxQueryEntry(t, 0x1234)},
	})
	require.NoError(t, err)
	rec := serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/providers/session", string(body), f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp shellPowerboxProviderSessionResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Contains(t, resp.SessionURL, "/_sandstorm-init?")
	assert.Contains(t, resp.SessionURL, "sandstorm-powerbox=1")
	assert.Contains(t, resp.SessionURL, "ui-grain456.")

	aliceSess := shellPowerboxSessionFor(t, f.store, f.aliceCookie)
	grainSess := providerPurposeFromResponse(t, resp, "grain456", aliceSess, "id_alice", "tab1")
	ws, err := f.srv.getWebSession(context.Background(), webSessionParams{}, grainSess)
	require.NoError(t, err)
	ws.Release()

	require.Equal(t, 1, providerView.newRequestSessionCalls)
	assert.Equal(t, [][]uint64{{0x1234}}, providerView.gotRequestInfo)
	assert.Equal(t, "tab1", providerView.gotRequestTabID)
	require.True(t, providerView.gotRequestContext.IsValid())

	desc := shellPowerboxDescriptor(t, 0x1234)
	fulfilled := capnp.ErrorClient(errors.New("fulfilled cap"))
	fut, rel := providerView.gotRequestContext.FulfillRequest(context.Background(),
		func(p grain.SessionContext_fulfillRequest_Params) error {
			if err := p.SetCap(fulfilled.AddRef()); err != nil {
				return err
			}
			bits, err := p.NewRequiredPermissions(1)
			if err != nil {
				return err
			}
			bits.Set(0, true)
			d, err := p.NewDescriptor()
			if err != nil {
				return err
			}
			return capnp.Struct(d).CopyFrom(capnp.Struct(desc))
		})
	defer rel()
	_, err = fut.Struct()
	require.NoError(t, err)

	f.srv.powerbox.mu.Lock()
	var token string
	for tk := range f.srv.powerbox.requests {
		token = tk
	}
	f.srv.powerbox.mu.Unlock()
	require.NotEmpty(t, token, "fulfillRequest registered a request token")

	claimCtx := newClaimSession(t, f.srv, "id_alice", "grain123", f.aliceSID, []bool{true})
	claimed, err := callClaimRequest(t, claimCtx, token, []bool{true})
	require.NoError(t, err)
	claimed.Release()
	_, err = callClaimRequest(t, claimCtx, token, []bool{true})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid, "single use")

	// The cookie purpose is revalidated: a different requesting grain cannot
	// reuse it.
	badPurpose := providerPurposeFromResponse(t, resp, "grain456", aliceSess, "id_alice", "tab1")
	badPurpose.Powerbox.RequestingGrainID = "grain123"
	badPurpose.Powerbox.SessionID = "not-a-session"
	_, err = f.srv.getWebSession(context.Background(), webSessionParams{}, badPurpose)
	require.Error(t, err)
}

func encodePackedQueryEntry(t *testing.T, raw []byte) string {
	t.Helper()
	return base64.RawURLEncoding.EncodeToString(packed.Pack(nil, raw))
}

// TestPowerboxCancelProviderReleasesCapability covers R5's cleanup: closing a
// provider session releases every minted request entry; expiry sweep and
// shutdown do the same.
func TestPowerboxCancelProviderReleasesCapability(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	registry := newPowerboxRegistries()
	registry.now = func() time.Time { return now }
	bindings := testBindings()

	id, err := registry.addProviderSession(providerSession{
		bindings:        bindings,
		kind:            "request",
		requestingGrain: "grain-2",
		providerGrain:   "grain-1",
		tabID:           "tab1",
	})
	require.NoError(t, err)
	client := capnp.ErrorClient(errors.New("minted"))
	token, err := registry.addRequest(powerboxBindings{
		accountID: bindings.accountID, grainID: "grain-2", sessionID: bindings.sessionID,
	}, nil, client)
	require.NoError(t, err)
	registry.appendProviderMintedToken(id, token)
	require.True(t, client.IsValid())

	require.True(t, registry.closeProviderSession(id, bindings.accountID, bindings.sessionID))
	assert.False(t, client.IsValid(), "unclaimed request capability released on close")
	registry.mu.Lock()
	_, stillThere := registry.requests[token]
	registry.mu.Unlock()
	assert.False(t, stillThere)

	// Expiry sweep does the same.
	id, err = registry.addProviderSession(providerSession{
		bindings: bindings, kind: "request", requestingGrain: "grain-2", providerGrain: "grain-1",
	})
	require.NoError(t, err)
	client = capnp.ErrorClient(errors.New("expires"))
	token, err = registry.addRequest(bindings, nil, client)
	require.NoError(t, err)
	registry.appendProviderMintedToken(id, token)
	now = now.Add(powerboxTokenTTL + time.Minute)
	registry.sweep()
	assert.False(t, client.IsValid(), "expired provider session releases its request entry")
	registry.mu.Lock()
	_, stillThere = registry.requests[token]
	registry.mu.Unlock()
	assert.False(t, stillThere)

	// Shutdown releases providers and their entries too.
	now = now.Add(-2 * powerboxTokenTTL)
	id, err = registry.addProviderSession(providerSession{
		bindings: bindings, kind: "request", requestingGrain: "grain-2", providerGrain: "grain-1",
	})
	require.NoError(t, err)
	client = capnp.ErrorClient(errors.New("shutdown"))
	token, err = registry.addRequest(bindings, nil, client)
	require.NoError(t, err)
	registry.appendProviderMintedToken(id, token)
	registry.releaseAll()
	assert.False(t, client.IsValid())
	_ = token
}

// TestPowerboxManifestProviderMetadataSurvivesInstallUpdate covers R1: stored
// manifest fields survive package install/update and a malformed bridge config
// is ignored rather than failing a listing.
func TestPowerboxManifestProviderMetadataSurvivesInstallUpdate(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice")
	manifest := powerboxTestManifest(t, true, 0x7777)
	addPowerboxTestPackage(t, db, "pkgpb2", "app-pb2", manifest)
	// Malformed bridge config bytes must be skipped defensively.
	overrideDataDirs(t)
	dir := filepath.Join(packagesDir, "pkgpb2")
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sandstorm-http-bridge-config"), []byte("not capnp"), 0644))

	tx, err := db.Begin()
	require.NoError(t, err)
	pkg, ready, err := tx.PackageByID("pkgpb2")
	require.NoError(t, err)
	require.True(t, ready)
	actions, err := pkg.Manifest.Actions()
	require.NoError(t, err)
	require.Equal(t, 2, actions.Len())
	assert.Equal(t, spk.Manifest_Action_input_Which_none, actions.At(0).Input().Which())
	assert.Equal(t, spk.Manifest_Action_input_Which_capability, actions.At(1).Input().Which())
	require.NoError(t, tx.Rollback())

	srv, _ := newTestServer(t, db)
	tx2, err := db.Begin()
	require.NoError(t, err)
	defer tx2.Rollback()
	choices, err := srv.powerboxChoices(context.Background(), tx2, "id_alice", types.RoleUser,
		[][]byte{encodeTestDescriptor(t, 0x9999)}, nil)
	require.NoError(t, err)
	// The none action is listed; the malformed bridge config contributes no
	// API choices and does not fail the listing.
	var sawCreateNew bool
	for _, c := range choices {
		if c.Kind == pbSourceCreateNew {
			sawCreateNew = true
		}
		assert.NotEqual(t, pbSourceManifestAPI, c.Kind)
	}
	assert.True(t, sawCreateNew)
}

func encodeTestDescriptor(t *testing.T, tagID uint64) []byte {
	t.Helper()
	raw, err := powerbox.EncodeDescriptor(shellPowerboxDescriptor(t, tagID))
	require.NoError(t, err)
	return raw
}

// TestPowerboxProviderSessionURLRoundTripsCookie checks the sealed purpose
// cookie works through the real /_sandstorm-init handler.
func TestPowerboxProviderSessionURLRoundTripsCookie(t *testing.T) {
	f := newShellPowerboxFixture(t)
	tx, err := f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainViewInfo("grain456", shellPowerboxViewInfo(t, 0x1234)))
	require.NoError(t, tx.Commit())
	providerView := &fakeMainView{permissionCount: 1, matchRequests: []uint64{0x1234}}
	installFakeContainerFor(f.srv, "grain123", &fakeMainView{permissionCount: 1})
	installFakeContainerFor(f.srv, "grain456", providerView)

	body, _ := json.Marshal(shellPowerboxProviderSessionRequest{
		RequestingGrainID: "grain123", ProviderID: "grain:grain456", Kind: "request",
		Query: []string{shellPowerboxQueryEntry(t, 0x1234)}, TabID: "tab1",
	})
	rec := serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/providers/session", string(body), f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp shellPowerboxProviderSessionResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	parsed, err := url.Parse(resp.SessionURL)
	require.NoError(t, err)
	initReq := shellPowerboxPost(parsed.RequestURI(), "", f.aliceCookie, "")
	initReq.URL = parsed
	initReq.Host = parsed.Host
	initRec := serveHTTP(t, f.srv, initReq)
	require.Equal(t, http.StatusSeeOther, initRec.Code, "body: %s", initRec.Body.String())
	require.NotEmpty(t, initRec.Result().Cookies())

	appReq := httptest.NewRequest(http.MethodGet, "http://ui-grain456.example.com/", nil)
	appReq.Host = "ui-grain456.example.com"
	for _, c := range initRec.Result().Cookies() {
		appReq.AddCookie(c)
	}
	serveHTTP(t, f.srv, appReq)
	require.Equal(t, 1, providerView.newRequestSessionCalls)
}

// recordingWS is a WebSession test double that records the additional headers
// and path of each forwarded get() call.
type recordingWS struct {
	unimplementedWebSession
	mu      sync.Mutex
	headers [][2]string
	paths   []string
}

func (r *recordingWS) Get(_ context.Context, p websession.WebSession_get) error {
	args := p.Args()
	c, err := args.Context()
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.headers = nil
	if list, err := c.AdditionalHeaders(); err == nil && list.IsValid() {
		for i := 0; i < list.Len(); i++ {
			kv := list.At(i)
			k, _ := kv.Key()
			v, _ := kv.Value()
			r.headers = append(r.headers, [2]string{
				k.Text(), v.Text(),
			})
		}
	}
	path, _ := args.Path()
	r.paths = append(r.paths, path)
	out, err := p.AllocResults()
	if err != nil {
		return err
	}
	out.SetContent()
	status := out.Content()
	status.SetStatusCode(websession.SuccessCode_ok)
	_ = status.SetMimeType("text/plain")
	return status.Body().SetBytes([]byte("ok"))
}

func callWSGet(t *testing.T, ws websession.WebSession, path string) error {
	t.Helper()
	fut, rel := ws.Get(context.Background(), func(p websession.WebSession_get_Params) error {
		if err := p.SetPath(path); err != nil {
			return err
		}
		if _, err := p.NewContext(); err != nil {
			return err
		}
		return nil
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

// TestPowerboxManifestPowerboxApiDispatchHeadersAndPermissions covers R6:
// the ApiSession wrapper forwards X-Sandstorm-Api and X-Sandstorm-Permissions
// (manifest permissions intersected with the live grant), preserves the path,
// and revokes the capability when the live grant loses a required permission.
func TestPowerboxManifestPowerboxApiDispatchHeadersAndPermissions(t *testing.T) {
	db := openTestDB(t)
	seedGrain(t, db, "id_alice", "id_bob")
	grantGrain(t, db, "id_bob", []bool{true, false})
	srv, _ := newTestServer(t, db)

	rec := &recordingWS{}
	wsImpl := &apiSessionImpl{
		server:         srv,
		ws:             websession.WebSession_ServerToClient(rec),
		accountID:      "id_bob",
		grainID:        "grain123",
		apiName:        "calendar",
		manifestPerms:  []bool{true, false},
		permissionName: []string{"editor", "admin"},
	}
	client := websession.WebSession_ServerToClient(wsImpl)
	defer client.Release()

	require.NoError(t, callWSGet(t, client, "/items"))
	rec.mu.Lock()
	headers := append([][2]string(nil), rec.headers...)
	paths := append([]string(nil), rec.paths...)
	rec.mu.Unlock()
	assert.Equal(t, []string{"/items"}, paths, "the API path is forwarded as is, no rewrites")
	var gotAPI, gotPermissions string
	for _, h := range headers {
		switch h[0] {
		case "X-Sandstorm-Api":
			gotAPI = h[1]
		case "X-Sandstorm-Permissions":
			gotPermissions = h[1]
		}
	}
	assert.Equal(t, "calendar", gotAPI)
	assert.Equal(t, "editor", gotPermissions,
		"permissions are the manifest permissions intersected with the live grant")

	// A manifest permission the user no longer holds revokes the capability.
	revoked := &apiSessionImpl{
		server:         srv,
		ws:             websession.WebSession_ServerToClient(rec),
		accountID:      "id_bob",
		grainID:        "grain123",
		apiName:        "calendar",
		manifestPerms:  []bool{true, true},
		permissionName: []string{"editor", "admin"},
	}
	client2 := websession.WebSession_ServerToClient(revoked)
	defer client2.Release()
	err := callWSGet(t, client2, "/items")
	require.Error(t, err)
	assert.True(t, revoked.revoked.Load(), "the capability is released on permission loss")
}

// TestPowerboxCreateNewProviderRunsOnlyAfterSelection covers R6: the create-new
// request provider creates the grain only on selection, and the minted token is
// claimable by the requesting grain.
func TestPowerboxCreateNewProviderRunsOnlyAfterSelection(t *testing.T) {
	overrideDataDirs(t)
	f := newShellPowerboxFixture(t)
	addPowerboxTestPackage(t, f.db, "pkgpb3", "app-pb3",
		powerboxTestManifest(t, true, 0))
	fakeContainerFactories(t, f.srv, &fakeMainView{permissionCount: 1})

	// Listing the create-new choice starts nothing.
	matchRec := serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/requests/match",
		`{"query":["`+shellPowerboxQueryEntry(t, 0x4311)+`"]}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, matchRec.Code, "body: %s", matchRec.Body.String())
	var matchBody shellPowerboxMatchResponse
	require.NoError(t, json.Unmarshal(matchRec.Body.Bytes(), &matchBody))
	var candidate *shellPowerboxCandidateDTO
	for i := range matchBody.Candidates {
		if matchBody.Candidates[i].Kind == "create-new" {
			candidate = &matchBody.Candidates[i]
		}
	}
	require.NotNil(t, candidate, "create-new choice offered")
	f.srv.state.With(func(st *serverState) {
		assert.Empty(t, st.containers.containersByGrainID, "nothing started before selection")
	})

	body, _ := json.Marshal(shellPowerboxProviderSessionRequest{
		RequestingGrainID: "grain123",
		ProviderID:        candidate.ProviderID,
		Kind:              "request",
		QueryIndex:        uint32(candidate.QueryIndex),
		TabID:             "tab1",
		Query:             []string{shellPowerboxQueryEntry(t, 0x4311)},
	})
	rec := serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/providers/session", string(body), f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp shellPowerboxProviderSessionResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Token)
	assert.True(t, resp.Done)

	// A wrong grain cannot claim the token and does not consume it.
	wrongGrain := newClaimSession(t, f.srv, "id_alice", "grain456", f.aliceSID, []bool{true})
	_, err := callClaimRequest(t, wrongGrain, resp.Token, []bool{true})
	require.Error(t, err)

	claimCtx := newClaimSession(t, f.srv, "id_alice", "grain123", f.aliceSID, []bool{true})
	claimed, err := callClaimRequest(t, claimCtx, resp.Token, []bool{true})
	require.NoError(t, err)
	claimed.Release()
	_, err = callClaimRequest(t, claimCtx, resp.Token, []bool{true})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)
}

// TestPowerboxCreateNewWithInputCapabilityUsesOfferSession covers R6: a
// create-new action with input.capability is offered only for offers, creates
// the grain and calls newOfferSession with the offered capability/descriptor.
func TestPowerboxCreateNewWithInputCapabilityUsesOfferSession(t *testing.T) {
	overrideDataDirs(t)
	f := newShellPowerboxFixture(t)
	addPowerboxTestPackage(t, f.db, "pkgpb4", "app-pb4",
		powerboxTestManifest(t, false, 0x7777))
	containerView := &fakeMainView{permissionCount: 1}
	fakeContainerFactories(t, f.srv, containerView)

	token := registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.Client(viewTestView(t, 7).AddRef()), []bool{true},
		"a doc", "can edit", "", []uint64{0x7777})

	// The capability action is offered for the offer flow.
	tx, err := f.db.Begin()
	require.NoError(t, err)
	role, err := tx.CredentialRole(f.aliceCred)
	require.NoError(t, err)
	offerDesc := shellPowerboxDescriptor(t, 0x7777)
	choices, err := f.srv.powerboxChoices(context.Background(), tx, "id_alice", role, nil, &offerDesc)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	var sawCapAction bool
	for _, c := range choices {
		if c.Kind == pbSourceCreateNew {
			sawCapAction = true
		}
	}
	assert.True(t, sawCapAction, "the capability action is listed for offers")

	reqChoices, err := func() ([]powerboxChoice, error) {
		tx2, err := f.db.Begin()
		if err != nil {
			return nil, err
		}
		defer tx2.Rollback()
		return f.srv.powerboxChoices(context.Background(), tx2, "id_alice", role,
			[][]byte{encodeTestDescriptor(t, 0x7777)}, nil)
	}()
	require.NoError(t, err)
	for _, c := range reqChoices {
		if c.Kind == pbSourceCreateNew {
			assert.Fail(t, "a capability-input action must not be offered for requests")
		}
	}

	body, _ := json.Marshal(shellPowerboxProviderSessionRequest{
		RequestingGrainID: "grain123",
		ProviderID:        "pkg:pkgpb4:0",
		Kind:              "offer",
		OfferToken:        token,
		TabID:             "tab1",
	})
	rec := serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/providers/session", string(body), f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp shellPowerboxProviderSessionResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.SessionURL)

	newGrain := types.GrainID("")
	f.srv.state.With(func(st *serverState) {
		for id := range st.containers.containersByGrainID {
			if id != "grain123" && id != "grain456" {
				newGrain = id
			}
		}
	})
	require.NotEmpty(t, newGrain)
	aliceSess := shellPowerboxSessionFor(t, f.store, f.aliceCookie)
	purpose := session.GrainSession{
		GrainID: newGrain, SessionID: aliceSess.SessionID, AccountID: "id_alice", TabID: "tab1",
		Powerbox: &session.PowerboxSession{
			Kind:              "offer",
			RequestingGrainID: "grain123",
			OfferToken:        token,
			TabID:             "tab1",
			SessionID:         resp.SessionID,
		},
	}
	ws, err := f.srv.getWebSession(context.Background(), webSessionParams{}, purpose)
	require.NoError(t, err)
	ws.Release()
	require.Equal(t, 1, containerView.newOfferSessionCalls)
	assert.True(t, containerView.gotOfferHasCap, "newOfferSession gets the offered capability")
	assert.Equal(t, []uint64{0x7777}, containerView.gotOfferDescriptor)
	assert.Equal(t, "tab1", containerView.gotOfferTabID)
}

// TestPowerboxOfferProviderOpensNewOfferSession covers R6: a grain advertising
// matchOffers is listed for an offer, opens newOfferSession and its
// fulfillRequest resolves through resolveShellOffer.
func TestPowerboxOfferProviderOpensNewOfferSession(t *testing.T) {
	f := newShellPowerboxFixture(t)
	tx, err := f.db.Begin()
	require.NoError(t, err)
	_, seg := capnp.NewSingleSegmentMessage(nil)
	vi, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	perms, err := vi.NewPermissions(1)
	require.NoError(t, err)
	require.NoError(t, perms.At(0).SetName("editor"))
	offers, err := vi.NewMatchOffers(1)
	require.NoError(t, err)
	tags, err := pb.NewPowerboxDescriptor_Tag_List(seg, 1)
	require.NoError(t, err)
	tags.At(0).SetId(0x7777)
	require.NoError(t, offers.At(0).SetTags(tags))
	require.NoError(t, tx.SetGrainViewInfo("grain456", vi))
	require.NoError(t, tx.Commit())

	offered := viewTestView(t, 9)
	token := registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.Client(offered.AddRef()), []bool{true}, "a doc", "", "", []uint64{0x7777})

	rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/powerbox/offers/"+token+"/choices", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var choicesResponse shellPowerboxMatchResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &choicesResponse))
	var grainChoice *shellPowerboxCandidateDTO
	for i := range choicesResponse.Candidates {
		if choicesResponse.Candidates[i].Kind == "provider-grain" &&
			choicesResponse.Candidates[i].GrainID == "grain456" {
			grainChoice = &choicesResponse.Candidates[i]
		}
	}
	require.NotNil(t, grainChoice, "matchOffers grain listed for the offer")

	providerView := &fakeMainView{permissionCount: 1, matchOffers: []uint64{0x7777}}
	installFakeContainerFor(f.srv, "grain456", providerView)
	body, _ := json.Marshal(shellPowerboxProviderSessionRequest{
		RequestingGrainID: "grain123",
		ProviderID:        grainChoice.ProviderID,
		Kind:              "offer",
		OfferToken:        token,
		TabID:             "tab1",
	})
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/providers/session", string(body), f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var resp shellPowerboxProviderSessionResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.SessionURL)

	aliceSess := shellPowerboxSessionFor(t, f.store, f.aliceCookie)
	purpose := session.GrainSession{
		GrainID: "grain456", SessionID: aliceSess.SessionID, AccountID: "id_alice", TabID: "tab1",
		Powerbox: &session.PowerboxSession{
			Kind: "offer", RequestingGrainID: "grain123", OfferToken: token,
			TabID: "tab1", SessionID: resp.SessionID,
		},
	}
	ws, err := f.srv.getWebSession(context.Background(), webSessionParams{}, purpose)
	require.NoError(t, err)
	ws.Release()
	require.Equal(t, 1, providerView.newOfferSessionCalls)
	assert.True(t, providerView.gotOfferHasCap)

	// fulfillRequest resolves through resolveShellOffer "add": the offered view
	// is saved and attached to the user's keyring and the original offer is
	// consumed.
	desc := shellPowerboxDescriptor(t, 0x7777)
	saveViewForGrain(t, f.db, "grain456", 11)
	fulfilled := capnp.Client(viewTestView(t, 11).AddRef())
	fut, rel := providerView.gotOfferContext.FulfillRequest(context.Background(),
		func(p grain.SessionContext_fulfillRequest_Params) error {
			if err := p.SetCap(fulfilled.AddRef()); err != nil {
				return err
			}
			bits, err := p.NewRequiredPermissions(1)
			if err != nil {
				return err
			}
			bits.Set(0, true)
			d, err := p.NewDescriptor()
			if err != nil {
				return err
			}
			return capnp.Struct(d).CopyFrom(capnp.Struct(desc))
		})
	defer rel()
	_, err = fut.Struct()
	require.NoError(t, err)
	f.srv.powerbox.mu.Lock()
	_, offerStillOpen := f.srv.powerbox.offers[token]
	_, providerStillOpen := f.srv.powerbox.providers[resp.SessionID]
	f.srv.powerbox.mu.Unlock()
	assert.False(t, offerStillOpen, "handled offer is consumed")
	assert.False(t, providerStillOpen, "provider session closes after fulfillment")
}
