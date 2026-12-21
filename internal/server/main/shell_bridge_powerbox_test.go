package servermain

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/packed"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// shellPowerboxFixture is an on-disk test server with alice (owner of
// grain123 "Alpha" and grain456 "Beta") and bob (no access), each with a live
// session cookie and CSRF token.
type shellPowerboxFixture struct {
	db          database.DB
	srv         *server
	store       session.Store
	aliceCookie *http.Cookie
	bobCookie   *http.Cookie
	aliceCSRF   string
	bobCSRF     string
	aliceCred   types.Credential
	bobCred     types.Credential
	aliceSID    []byte
	bobSID      []byte
}

func shellPowerboxSessionFor(t *testing.T, store session.Store, cookie *http.Cookie) session.UserSession {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	var sess session.UserSession
	require.NoError(t, session.ReadCookie(store, req, &sess))
	return sess
}

func newShellPowerboxFixture(t *testing.T) *shellPowerboxFixture {
	t.Helper()
	db, _ := openTestDBFile(t)
	t.Cleanup(func() { _ = db.Close() })

	tx := beginTestTx(t, db)
	aliceCred := addTestAccountWithCredential(t, tx, "id_alice", types.RoleUser)
	bobCred := addTestAccountWithCredential(t, tx, "id_bob", types.RoleUser)
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain123", PkgID: "pkg123", OwnerID: "id_alice", Title: "Alpha",
	}))
	require.NoError(t, tx.AddGrain(database.NewGrain{
		GrainID: "grain456", PkgID: "pkg123", OwnerID: "id_alice", Title: "Beta",
	}))
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	aliceCookie := addLiveSession(t, srv, store, aliceCred)
	bobCookie := addLiveSession(t, srv, store, bobCred)
	return &shellPowerboxFixture{
		db:          db,
		srv:         srv,
		store:       store,
		aliceCookie: aliceCookie,
		bobCookie:   bobCookie,
		aliceCSRF:   csrfFor(t, srv, aliceCookie),
		bobCSRF:     csrfFor(t, srv, bobCookie),
		aliceCred:   aliceCred,
		bobCred:     bobCred,
		aliceSID:    shellPowerboxSessionFor(t, store, aliceCookie).SessionID,
		bobSID:      shellPowerboxSessionFor(t, store, bobCookie).SessionID,
	}
}

// shellPowerboxDescriptor builds a standalone descriptor carrying the given
// tag ids.
func shellPowerboxDescriptor(t *testing.T, tagIDs ...uint64) pb.PowerboxDescriptor {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	d, err := pb.NewRootPowerboxDescriptor(seg)
	require.NoError(t, err)
	tags, err := pb.NewPowerboxDescriptor_Tag_List(seg, int32(len(tagIDs)))
	require.NoError(t, err)
	for i, id := range tagIDs {
		tags.At(i).SetId(id)
	}
	require.NoError(t, d.SetTags(tags))
	return d
}

// shellPowerboxQueryEntry encodes a descriptor the way an app's postMessage
// query carries it: base64 of the descriptor bytes.
func shellPowerboxQueryEntry(t *testing.T, tagIDs ...uint64) string {
	t.Helper()
	raw, err := powerbox.EncodeDescriptor(shellPowerboxDescriptor(t, tagIDs...))
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(packed.Pack(nil, raw))
}

// shellPowerboxViewInfo builds a cached ViewInfo whose matchRequests are
// descriptors carrying one tag each.
func shellPowerboxViewInfo(t *testing.T, provisionIDs ...uint64) grain.UiView_ViewInfo {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	vi, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	descs, err := vi.NewMatchRequests(int32(len(provisionIDs)))
	require.NoError(t, err)
	for i, id := range provisionIDs {
		tags, err := pb.NewPowerboxDescriptor_Tag_List(seg, 1)
		require.NoError(t, err)
		tags.At(0).SetId(id)
		require.NoError(t, descs.At(i).SetTags(tags))
	}
	return vi
}

// shellPowerboxDisplay builds display info with the given title, verb phrase
// and description.
func shellPowerboxDisplay(t *testing.T, title, verb, description string) pb.PowerboxDisplayInfo {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	info, err := pb.NewRootPowerboxDisplayInfo(seg)
	require.NoError(t, err)
	if title != "" {
		text, err := info.NewTitle()
		require.NoError(t, err)
		require.NoError(t, text.SetDefaultText(title))
	}
	if verb != "" {
		text, err := info.NewVerbPhrase()
		require.NoError(t, err)
		require.NoError(t, text.SetDefaultText(verb))
	}
	if description != "" {
		text, err := info.NewDescription()
		require.NoError(t, err)
		require.NoError(t, text.SetDefaultText(description))
	}
	return info
}

// registerShellTestOffer puts an offer in the server registry for account and
// session, handing the registry ownership of offered.
func registerShellTestOffer(
	t *testing.T,
	srv *server,
	accountID types.AccountID,
	sid []byte,
	offered capnp.Client,
	perms []bool,
	title, verb, description string,
	tags []uint64,
) string {
	t.Helper()
	token, err := srv.powerbox.addOffer(
		powerboxBindings{accountID: accountID, grainID: "grain123", sessionID: session.IDKey(sid)},
		perms,
		shellPowerboxDescriptor(t, tags...),
		shellPowerboxDisplay(t, title, verb, description),
		offered,
	)
	require.NoError(t, err)
	return token
}

func shellPowerboxPost(path, body string, cookie *http.Cookie, csrf string) *http.Request {
	return shellGrainsPost(path, body, cookie, csrf)
}

// TestShellPendingOffers covers M12-16 R1/R3: the pending-offer DTO carries
// token, offering grain, display text and 16-hex-digit tag strings, offers are
// listed oldest first, and another account or browser session sees none.
func TestShellPendingOffers(t *testing.T) {
	f := newShellPowerboxFixture(t)

	first := registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.ErrorClient(assert.AnError), []bool{true},
		"a document", "can edit", "a shared document", []uint64{0x1234, 0x20000000000001})
	time.Sleep(2 * time.Millisecond)
	second := registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.ErrorClient(assert.AnError), []bool{true},
		"another document", "", "", nil)

	rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/powerbox/offers", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body shellPendingOffersResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())
	require.Len(t, body.Offers, 2)

	assert.Equal(t, first, body.Offers[0].Token)
	assert.Equal(t, "grain123", body.Offers[0].GrainID)
	assert.Equal(t, "a document", body.Offers[0].Title)
	assert.Equal(t, "can edit", body.Offers[0].VerbPhrase)
	assert.Equal(t, "a shared document", body.Offers[0].Description)
	assert.Equal(t, []string{"0x0000000000001234", "0x0020000000000001"}, body.Offers[0].Tags)
	assert.Equal(t, second, body.Offers[1].Token)
	assert.Empty(t, body.Offers[1].Tags, "a tagless offer has an empty array, not null")
	assert.NotContains(t, rec.Body.String(), "null", "tags must be an empty array")

	// Another account sees nothing.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/powerbox/offers", f.bobCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var other shellPendingOffersResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &other))
	assert.Empty(t, other.Offers)
	assert.Contains(t, rec.Body.String(), `"offers":[]`)

	// The same account in another browser session sees nothing.
	otherCookie := addLiveSession(t, f.srv, f.store, f.aliceCred)
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/powerbox/offers", otherCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &other))
	assert.Empty(t, other.Offers)
}

// TestShellAcceptOffer covers M12-16 R1/R3: add/open/save/dismiss through the
// bridge JSON endpoint, the viewId response, wrong-session and unknown-token
// refusals, and that offer tokens never reach the log.
func TestShellAcceptOffer(t *testing.T) {
	f := newShellPowerboxFixture(t)
	saveViewForGrain(t, f.db, "grain123", 7)
	view := viewTestView(t, 7)

	// add: attaches the view and returns the new keyring id as base64url.
	token := registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.Client(view.AddRef()), []bool{true}, "a document", "", "", []uint64{0x1})
	rec := serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+token+"/accept", `{"action":"add"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var added shellAcceptOfferResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &added))
	require.NotEmpty(t, added.ViewID)
	decodedID, err := base64.RawURLEncoding.DecodeString(added.ViewID)
	require.NoError(t, err)
	views := keyringViews(t, f.db, "id_alice")
	require.Len(t, views, 1)
	assert.Equal(t, string(decodedID), string(views[0].ID))
	assert.Equal(t, "grain123", string(views[0].GrainID))

	// The registration is consumed: pending offers are empty and a replay 404s.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/powerbox/offers", f.aliceCookie))
	var pending shellPendingOffersResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &pending))
	assert.Empty(t, pending.Offers)
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+token+"/accept", `{"action":"add"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	assert.Equal(t, http.StatusNotFound, rec.Code)

	// open returns a view id; save attaches without one and returns {}.
	token = registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.Client(view.AddRef()), []bool{true}, "a document", "", "", nil)
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+token+"/accept", `{"action":"open"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var opened shellAcceptOfferResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &opened))
	assert.NotEmpty(t, opened.ViewID)

	token = registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.Client(view.AddRef()), []bool{true}, "a document", "", "", nil)
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+token+"/accept", `{"action":"save"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "{}\n", rec.Body.String())

	// dismiss releases the capability and attaches nothing new.
	offered := capnp.ErrorClient(assert.AnError)
	require.True(t, offered.IsValid())
	token = registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		offered, []bool{true}, "a document", "", "", nil)
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+token+"/accept", `{"action":"dismiss"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "{}\n", rec.Body.String())
	assert.False(t, offered.IsValid(), "the dismissed offer's capability must be released")

	// A wrong session is refused with the invalid-token 404 and leaves the
	// offer in place for its owner.
	wrongToken := registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.Client(view.AddRef()), []bool{true}, "a document", "", "", nil)
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+wrongToken+"/accept", `{"action":"add"}`,
		f.bobCookie, f.bobCSRF,
	))
	require.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
	var errBody struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	assert.Equal(t, ErrPowerboxTokenInvalid.Error(), errBody.Error)
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/powerbox/offers", f.aliceCookie))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &pending))
	require.Len(t, pending.Offers, 1)
	assert.Equal(t, wrongToken, pending.Offers[0].Token)
	// The rightful session can still accept it.
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+wrongToken+"/accept", `{"action":"add"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())

	// An unknown token is 404 with the same message, and an invalid action is
	// a 400 that leaves the offer in place.
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/no-such-token/accept", `{"action":"add"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	require.Equal(t, http.StatusNotFound, rec.Code, "body: %s", rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	assert.Equal(t, ErrPowerboxTokenInvalid.Error(), errBody.Error)
	badActionToken := registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.Client(view.AddRef()), []bool{true}, "a document", "", "", nil)
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+badActionToken+"/accept", `{"action":"bogus"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())

	// The CSRF header is required for the mutation.
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+badActionToken+"/accept", `{"action":"add"}`,
		f.aliceCookie, "",
	))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// Tokens never reach the log, including the invalid-token and
	// unauthenticated diagnostic paths.
	var buf bytes.Buffer
	f.srv.log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+badActionToken+"/accept", `{"action":"bogus"}`,
		f.aliceCookie, f.aliceCSRF,
	))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/offers/"+badActionToken+"/accept", `{"action":"add"}`,
		nil, "",
	))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.NotContains(t, buf.String(), badActionToken, "an offer token must never be logged")
}

// TestShellEventStream covers M12-16 R1/R3: an offer pushed to a subscribed
// shell arrives as an `event: offer` SSE frame with the offer DTO JSON, tag
// ids above 2^53 included, and the stream headers are set.
func TestShellEventStream(t *testing.T) {
	f := newShellPowerboxFixture(t)

	ts := httptest.NewServer(f.srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/shell/api/events", nil)
	require.NoError(t, err)
	req.Host = "example.com"
	req.AddCookie(f.aliceCookie)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	assert.Equal(t, "no-cache", resp.Header.Get("Cache-Control"))
	assert.Equal(t, "no", resp.Header.Get("X-Accel-Buffering"))

	const bigTag = uint64(0x0020000000000001) // above 2^53: not exact as a JSON number
	token := registerShellTestOffer(t, f.srv, "id_alice", f.aliceSID,
		capnp.ErrorClient(assert.AnError), []bool{true},
		"a document", "can edit", "a shared document", []uint64{bigTag})
	f.srv.powerbox.deliverOffer(context.Background(), token, powerboxBindings{
		accountID: "id_alice",
		grainID:   "grain123",
		sessionID: session.IDKey(f.aliceSID),
	}, f.srv.log)

	reader := bufio.NewReader(resp.Body)
	var eventLine, dataLine string
	for {
		line, err := reader.ReadString('\n')
		require.NoError(t, err, "the server never wrote an SSE frame")
		if strings.HasPrefix(line, "event: ") {
			eventLine = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		}
		if strings.HasPrefix(line, "data: ") {
			dataLine = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			break
		}
	}
	assert.Equal(t, "offer", eventLine)
	var got shellPowerboxOfferDTO
	require.NoError(t, json.Unmarshal([]byte(dataLine), &got), "data: %s", dataLine)
	assert.Equal(t, token, got.Token)
	assert.Equal(t, "grain123", got.GrainID)
	assert.Equal(t, "a document", got.Title)
	assert.Equal(t, "can edit", got.VerbPhrase)
	assert.Equal(t, "a shared document", got.Description)
	assert.Equal(t, []string{"0x0020000000000001"}, got.Tags)
}

// TestShellEventStreamEndsOnShutdown covers the shutdown path: an open SSE
// stream is an in-flight HTTP request, so without the shutdown hook
// http.Server.Shutdown would wait out its whole grace period for it.
func TestShellEventStreamEndsOnShutdown(t *testing.T) {
	f := newShellPowerboxFixture(t)

	ts := httptest.NewUnstartedServer(f.srv.Handler())
	ts.Config.RegisterOnShutdown(f.srv.closeEventStreams)
	ts.Start()
	defer ts.Close()

	reqCtx, reqCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer reqCancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/shell/api/events", nil)
	require.NoError(t, err)
	req.Host = "example.com"
	req.AddCookie(f.aliceCookie)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer shutdownCancel()
	start := time.Now()
	require.NoError(t, ts.Config.Shutdown(shutdownCtx))
	assert.Less(t, time.Since(start), 2*time.Second,
		"shutdown must not wait out the grace period for an SSE stream")

	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, resp.Body)
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("SSE response did not end after shutdown")
	}
}

// TestShellPowerboxMatch covers M12-16 R1/R3: network candidate detection,
// matching against cached matchRequests, empty and malformed queries, and the
// title-then-grainId candidate order.
func TestShellPowerboxMatch(t *testing.T) {
	f := newShellPowerboxFixture(t)
	tx, err := f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.SetGrainViewInfo("grain123", shellPowerboxViewInfo(t, 0x1234)))
	require.NoError(t, tx.SetGrainViewInfo("grain456", shellPowerboxViewInfo(t, 0x5678)))
	require.NoError(t, tx.Commit())

	postMatch := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		return serveHTTP(t, f.srv, shellPowerboxPost(
			"/shell/api/powerbox/requests/match", body, f.aliceCookie, f.aliceCSRF,
		))
	}

	// One grain matches the query.
	rec := postMatch(`{"query":["` + shellPowerboxQueryEntry(t, 0x1234) + `"]}`)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var matched shellPowerboxMatchResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &matched))
	require.Len(t, matched.Candidates, 1)
	assert.Equal(t, "grain123", matched.Candidates[0].GrainID)
	assert.Equal(t, "Alpha", matched.Candidates[0].Title)
	assert.False(t, matched.Candidates[0].Network)
	assert.Equal(t, 0, matched.Candidates[0].QueryIndex)

	// A network query produces the single platform candidate.
	netEntry := shellPowerboxQueryEntry(t, powerbox.IpNetworkTypeID)
	rec = postMatch(`{"query":["` + netEntry + `","` + netEntry + `"]}`)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	matched = shellPowerboxMatchResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &matched))
	require.Len(t, matched.Candidates, 1, "at most one network candidate")
	assert.True(t, matched.Candidates[0].Network)
	assert.Equal(t, "", matched.Candidates[0].GrainID)
	assert.Equal(t, "", matched.Candidates[0].Title)
	assert.Equal(t, 0, matched.Candidates[0].QueryIndex)

	// Mixed query: network candidate (empty title) sorts first, then Alpha
	// (query index 1), then Beta (query index 0).
	rec = postMatch(`{"query":["` + shellPowerboxQueryEntry(t, 0x5678) + `","` +
		shellPowerboxQueryEntry(t, 0x1234) + `","` + netEntry + `"]}`)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	matched = shellPowerboxMatchResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &matched))
	require.Len(t, matched.Candidates, 3)
	assert.True(t, matched.Candidates[0].Network)
	assert.Equal(t, 2, matched.Candidates[0].QueryIndex)
	assert.Equal(t, "grain123", matched.Candidates[1].GrainID)
	assert.Equal(t, "Alpha", matched.Candidates[1].Title)
	assert.Equal(t, 1, matched.Candidates[1].QueryIndex)
	assert.Equal(t, "grain456", matched.Candidates[2].GrainID)
	assert.Equal(t, "Beta", matched.Candidates[2].Title)
	assert.Equal(t, 0, matched.Candidates[2].QueryIndex)

	// Empty query is an empty candidate list, not an error.
	rec = postMatch(`{"query":[]}`)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	matched = shellPowerboxMatchResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &matched))
	assert.Empty(t, matched.Candidates)
	assert.Contains(t, rec.Body.String(), `"candidates":[]`)

	// A malformed query entry is a 400.
	rec = postMatch(`{"query":["not-base64!!!"]}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	var errBody struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	assert.Equal(t, "malformed query", errBody.Error)

	// The mutation endpoint requires CSRF.
	rec = serveHTTP(t, f.srv, shellPowerboxPost(
		"/shell/api/powerbox/requests/match", `{"query":[]}`, f.aliceCookie, "",
	))
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// TestShellPowerboxBegin covers M12-16 R1/R3: the bridge mints a single-use
// request token that the requesting grain's session can claim, and refuses an
// inaccessible grain, an out-of-range query index and a malformed query.
func TestShellPowerboxBegin(t *testing.T) {
	f := newShellPowerboxFixture(t)
	installFakeContainer(f.srv, &fakeMainView{permissionCount: 1})

	postBegin := func(cookie *http.Cookie, csrf, body string) *httptest.ResponseRecorder {
		t.Helper()
		return serveHTTP(t, f.srv, shellPowerboxPost(
			"/shell/api/powerbox/requests/begin", body, cookie, csrf,
		))
	}
	queryEntry := shellPowerboxQueryEntry(t, 0x1234)

	rec := postBegin(f.aliceCookie, f.aliceCSRF,
		`{"requestingGrainId":"grain456","pickedGrainId":"grain123","query":["`+queryEntry+`"],"queryIndex":0}`)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var minted shellPowerboxTokenResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &minted))
	require.NotEmpty(t, minted.Token)

	// The requesting grain's session can claim it and receives the picked
	// grain's MainView (the fake container installed above).
	ctx := newClaimSession(t, f.srv, "id_alice", "grain456", f.aliceSID, []bool{true})
	claimed, err := callClaimRequest(t, ctx, minted.Token, []bool{true})
	require.NoError(t, err)
	defer claimed.Release()
	viewInfoFut, rel := grain.UiView(claimed.AddRef()).GetViewInfo(context.Background(), nil)
	defer rel()
	viewInfo, err := viewInfoFut.Struct()
	require.NoError(t, err)
	perms, err := viewInfo.Permissions()
	require.NoError(t, err)
	assert.Equal(t, 1, perms.Len())

	// A caller with no access to the requesting grain is 403.
	var errBody struct {
		Error string `json:"error"`
	}
	rec = postBegin(f.bobCookie, f.bobCSRF,
		`{"requestingGrainId":"grain456","pickedGrainId":"grain123","query":["`+queryEntry+`"],"queryIndex":0}`)
	require.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	assert.Contains(t, errBody.Error, "no longer have access to the requesting grain")

	// With access to the requesting grain but not the picked one, 403 names
	// the picked grain.
	tx, err := f.db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain456", []bool{true}))
	require.NoError(t, tx.Commit())
	rec = postBegin(f.bobCookie, f.bobCSRF,
		`{"requestingGrainId":"grain456","pickedGrainId":"grain123","query":["`+queryEntry+`"],"queryIndex":0}`)
	require.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
	errBody.Error = ""
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	assert.Contains(t, errBody.Error, "no longer have access to the picked grain")

	// Out-of-range and negative query indexes, and a malformed query, are 400.
	rec = postBegin(f.aliceCookie, f.aliceCSRF,
		`{"requestingGrainId":"grain456","pickedGrainId":"grain123","query":["`+queryEntry+`"],"queryIndex":5}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	rec = postBegin(f.aliceCookie, f.aliceCSRF,
		`{"requestingGrainId":"grain456","pickedGrainId":"grain123","query":["`+queryEntry+`"],"queryIndex":-1}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	rec = postBegin(f.aliceCookie, f.aliceCSRF,
		`{"requestingGrainId":"grain456","pickedGrainId":"grain123","query":["not-base64!!!"],"queryIndex":0}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	assert.Equal(t, "malformed query", errBody.Error)

	// Missing ids are 400.
	rec = postBegin(f.aliceCookie, f.aliceCSRF,
		`{"requestingGrainId":"","pickedGrainId":"grain123","query":["`+queryEntry+`"],"queryIndex":0}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
}

// TestShellPowerboxNetwork covers M12-16 R1/R3: a valid host list mints a
// claimable token, policy-refused hosts (loopback) and empty host lists are
// refused, and the caller must have access to the requesting grain.
func TestShellPowerboxNetwork(t *testing.T) {
	f := newShellPowerboxFixture(t)

	postNetwork := func(cookie *http.Cookie, csrf, body string) *httptest.ResponseRecorder {
		t.Helper()
		return serveHTTP(t, f.srv, shellPowerboxPost(
			"/shell/api/powerbox/requests/network", body, cookie, csrf,
		))
	}

	rec := postNetwork(f.aliceCookie, f.aliceCSRF,
		`{"requestingGrainId":"grain456","hosts":["8.8.8.8"]}`)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var minted shellPowerboxTokenResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &minted))
	require.NotEmpty(t, minted.Token)

	ctx := newClaimSession(t, f.srv, "id_alice", "grain456", f.aliceSID, []bool{true})
	claimed, err := callClaimRequest(t, ctx, minted.Token, []bool{true})
	require.NoError(t, err)
	assert.True(t, claimed.IsValid())
	claimed.Release()

	// A loopback host is refused at approval time.
	rec = postNetwork(f.aliceCookie, f.aliceCSRF,
		`{"requestingGrainId":"grain456","hosts":["127.0.0.1"]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	var errBody struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	assert.Contains(t, errBody.Error, "127.0.0.1")

	// An empty host list is refused.
	rec = postNetwork(f.aliceCookie, f.aliceCSRF,
		`{"requestingGrainId":"grain456","hosts":[]}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())

	// A caller without access to the requesting grain is 403.
	rec = postNetwork(f.bobCookie, f.bobCSRF,
		`{"requestingGrainId":"grain456","hosts":["8.8.8.8"]}`)
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())
}
