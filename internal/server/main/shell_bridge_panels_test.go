package servermain

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apisession "zenhack.net/go/tempest/capnp/api-session"
	"zenhack.net/go/tempest/capnp/grain"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/database"
)

// shellPanelFixture is an on-disk test server with an owner (alice), a shared
// non-owner collaborator (bob, holding a keyring grant on grain123) and an
// admin, each with a live session cookie and CSRF token.
type shellPanelFixture struct {
	db          database.DB
	srv         *server
	aliceCookie *http.Cookie
	bobCookie   *http.Cookie
	adminCookie *http.Cookie
	aliceCSRF   string
	bobCSRF     string
	adminCSRF   string
}

func newShellPanelFixture(t *testing.T) *shellPanelFixture {
	t.Helper()
	db, _ := openTestDBFile(t)
	t.Cleanup(func() { _ = db.Close() })

	tx := beginTestTx(t, db)
	addTestAccount(t, tx, "id_alice")
	addTestAccount(t, tx, "id_bob")
	addTestGrain(t, tx, "grain123", "id_alice")
	addTestGrain(t, tx, "grain456", "id_alice")
	aliceCred := addTestCredential(t, tx, "id_alice")
	bobCred := addTestCredential(t, tx, "id_bob")
	adminCred := addTestAccountWithCredential(t, tx, "id_root", types.RoleAdmin)
	require.NoError(t, tx.AccountKeyring("id_bob").AttachGrain("grain123", []bool{true}))
	require.NoError(t, tx.Commit())

	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	aliceCookie := addLiveSession(t, srv, store, aliceCred)
	bobCookie := addLiveSession(t, srv, store, bobCred)
	adminCookie := addLiveSession(t, srv, store, adminCred)
	return &shellPanelFixture{
		db:          db,
		srv:         srv,
		aliceCookie: aliceCookie,
		bobCookie:   bobCookie,
		adminCookie: adminCookie,
		aliceCSRF:   csrfFor(t, srv, aliceCookie),
		bobCSRF:     csrfFor(t, srv, bobCookie),
		adminCSRF:   csrfFor(t, srv, adminCookie),
	}
}

func shellPanelGet(path string, cookie *http.Cookie) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "http://example.com"+path, nil)
	req.Host = "example.com"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

// TestShellDebugLog covers M12-09 R1/R3: line ordering, cursor, sinceSeq
// filtering, bad query rejection, owner-or-admin authorization and unknown
// grain handling.
func TestShellDebugLog(t *testing.T) {
	f := newShellPanelFixture(t)

	_, _ = f.srv.logRing("grain123").WriteStream("stdout", []byte("first line\n"))
	_, _ = f.srv.logRing("grain123").WriteStream("stderr", []byte("second line\n"))

	rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/debug-log", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))

	var body shellDebugLogResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())
	require.Len(t, body.Lines, 2)
	assert.Equal(t, uint64(1), body.Lines[0].Seq)
	assert.Equal(t, "stdout", body.Lines[0].Stream)
	assert.Equal(t, "first line", body.Lines[0].Text)
	assert.NotZero(t, body.Lines[0].Time, "line time is Unix milliseconds")
	assert.InDelta(t, time.Now().UnixMilli(), int64(body.Lines[0].Time), 5000)
	assert.Equal(t, uint64(2), body.Lines[1].Seq)
	assert.Equal(t, "stderr", body.Lines[1].Stream)
	assert.Equal(t, "second line", body.Lines[1].Text)
	assert.Equal(t, uint64(2), body.NextSeq)

	// Passing nextSeq back returns only newer lines.
	_, _ = f.srv.logRing("grain123").WriteStream("stdout", []byte("third line\n"))
	rec = serveHTTP(t, f.srv,
		shellPanelGet("/shell/api/grains/grain123/debug-log?sinceSeq=2", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code)
	body = shellDebugLogResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Len(t, body.Lines, 1)
	assert.Equal(t, uint64(3), body.Lines[0].Seq)
	assert.Equal(t, "third line", body.Lines[0].Text)
	assert.Equal(t, uint64(3), body.NextSeq)

	// Admins may read any grain's log.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/debug-log", f.adminCookie))
	require.Equal(t, http.StatusOK, rec.Code)

	// A plain collaborator with a grant is not owner or admin.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/debug-log", f.bobCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code, "body: %s", rec.Body.String())

	// Unknown grain is 404; a missing session is 401.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/nosuchgrain/debug-log", f.aliceCookie))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/debug-log", nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)

	// A non-integer or negative sinceSeq is rejected.
	for _, q := range []string{"sinceSeq=abc", "sinceSeq=-1", "sinceSeq=1.5"} {
		rec = serveHTTP(t, f.srv,
			shellPanelGet("/shell/api/grains/grain123/debug-log?"+q, f.aliceCookie))
		assert.Equal(t, http.StatusBadRequest, rec.Code, "query %q: %s", q, rec.Body.String())
	}
}

// TestShellUsage covers M12-09 R1/R3: the unavailable snapshot with effective
// configured limits, the live cgroup snapshot with limits and memory detail
// fields, sampledAt as RFC3339, and owner/admin authorization.
func TestShellUsage(t *testing.T) {
	f := newShellPanelFixture(t)

	// cgroup paths accept only 22-character grain ids.
	const usageGrainID = limitsTestGrainID
	tx := beginTestTx(t, f.db)
	addTestGrain(t, tx, usageGrainID, "id_alice")
	require.NoError(t, tx.Commit())

	oldBase := cgroup.BasePath
	cgroup.BasePath = filepath.Join(t.TempDir(), "tempest")
	t.Cleanup(func() { cgroup.BasePath = oldBase })

	rec := serveHTTP(t, f.srv,
		shellPanelGet("/shell/api/grains/"+string(usageGrainID)+"/usage", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var body shellUsageDTO
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())
	assert.False(t, body.Available)
	assert.Zero(t, body.MemoryCurrent)
	assert.Equal(t, uint64(2147483648), body.MemoryMax, "configured default limit shown when cgroup is absent")
	assert.Equal(t, uint64(50000), body.CPUMaxQuota)
	assert.Equal(t, uint64(100000), body.CPUMaxPeriod)
	assert.Equal(t, uint64(512), body.PidsMax)
	assert.Empty(t, body.SampledAt, "no sample means empty sampledAt")

	// A live cgroup directory supplies counters, its own limits and memory
	// detail fields.
	dir := filepath.Join(cgroup.BasePath, string(usageGrainID))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, content := range map[string]string{
		"memory.current": "2097152\n",
		"memory.max":     "536870912\n",
		"cpu.max":        "100000 100000\n",
		"cpu.stat":       "usage_usec 5000000\n",
		"pids.current":   "3\n",
		"pids.max":       "128\n",
		"memory.peak":    "4194304\n",
		"memory.stat":    "anon 1000\nfile 2000\nkernel 300\nslab 150\nsock 50\nshmem 25\n",
		"memory.events":  "high 2\nmax 1\noom 1\noom_kill 3\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}

	rec = serveHTTP(t, f.srv,
		shellPanelGet("/shell/api/grains/"+string(usageGrainID)+"/usage", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code)
	body = shellUsageDTO{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.True(t, body.Available)
	assert.Equal(t, uint64(2097152), body.MemoryCurrent)
	assert.Equal(t, uint64(536870912), body.MemoryMax)
	assert.Equal(t, uint64(5000000), body.CPUUsageUsec)
	assert.Equal(t, uint64(100000), body.CPUMaxQuota)
	assert.Equal(t, uint64(100000), body.CPUMaxPeriod)
	assert.Equal(t, uint64(3), body.PidsCurrent)
	assert.Equal(t, uint64(128), body.PidsMax)
	assert.Equal(t, uint64(4194304), body.MemoryPeak)
	assert.Equal(t, uint64(1000), body.MemoryAnon)
	assert.Equal(t, uint64(2000), body.MemoryFile)
	assert.Equal(t, uint64(300), body.MemoryKernel)
	assert.Equal(t, uint64(150), body.MemorySlab)
	assert.Equal(t, uint64(50), body.MemorySock)
	assert.Equal(t, uint64(25), body.MemoryShmem)
	assert.Equal(t, uint64(2), body.MemoryEventsHigh)
	assert.Equal(t, uint64(1), body.MemoryEventsMax)
	assert.Equal(t, uint64(1), body.MemoryEventsOom)
	assert.Equal(t, uint64(3), body.MemoryEventsOomKill)
	require.NotEmpty(t, body.SampledAt)
	_, err := time.Parse(time.RFC3339, body.SampledAt)
	assert.NoError(t, err, "sampledAt is RFC3339")

	rec = serveHTTP(t, f.srv,
		shellPanelGet("/shell/api/grains/"+string(usageGrainID)+"/usage", f.adminCookie))
	assert.Equal(t, http.StatusOK, rec.Code)
	rec = serveHTTP(t, f.srv,
		shellPanelGet("/shell/api/grains/"+string(usageGrainID)+"/usage", f.bobCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/nosuchgrain/usage", f.aliceCookie))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestShellCapabilities covers M12-09 R1/R3: offered descriptors/tags with the
// 64-bit tag id as lowercase hex, saved rows with an unpadded base64url hash
// prefix and kind, and owner/admin-only access.
func TestShellCapabilities(t *testing.T) {
	f := newShellPanelFixture(t)

	// Descriptor 1: preferred ApiSession tag with decoded details plus a high
	// unknown tag id.
	d1 := capabilityDescriptor(t, pb.PowerboxDescriptor_MatchQuality_preferred, []struct {
		id    uint64
		value func(*capnp.Segment) capnp.Ptr
	}{
		{id: apisession.ApiSession_TypeID, value: func(seg *capnp.Segment) capnp.Ptr {
			return apiSessionPowerboxTag(t, seg, "https://api.example", "basic", "read", "write")
		}},
		{id: 0xfedcba9876543210},
	})
	// Descriptor 2: unacceptable -> omitted.
	d2 := capabilityDescriptor(t, pb.PowerboxDescriptor_MatchQuality_unacceptable, []struct {
		id    uint64
		value func(*capnp.Segment) capnp.Ptr
	}{
		{id: 0x1234},
	})

	tx := beginTestTx(t, f.db)
	_, seg := capnp.NewSingleSegmentMessage(nil)
	viewInfo, err := grain.NewRootUiView_ViewInfo(seg)
	require.NoError(t, err)
	reqs, err := viewInfo.NewMatchRequests(2)
	require.NoError(t, err)
	for i, d := range []pb.PowerboxDescriptor{d1, d2} {
		require.NoError(t, capnp.Struct(reqs.At(i)).CopyFrom(capnp.Struct(d)))
	}
	require.NoError(t, tx.SetGrainViewInfo("grain123", viewInfo))
	require.NoError(t, tx.Commit())

	token := []byte("super-secret-capability-token-1234")
	prefix := saveTestCapability(t, f.db, "grain123", token,
		"address book\nwith a newline", 71)
	// A user's keyring view is not part of the grain's saved list.
	addKeyringView(t, f.db, "id_alice", "grain123", 99)

	rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/capabilities", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.False(t, strings.Contains(rec.Body.String(), string(token)),
		"the capabilities DTO must never carry a token")

	var body shellCapabilitiesResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), "body: %s", rec.Body.String())
	require.Len(t, body.Offered, 1, "unacceptable descriptors are omitted")
	assert.Equal(t, "preferred", body.Offered[0].Quality)
	require.Len(t, body.Offered[0].Tags, 2)

	tag0 := body.Offered[0].Tags[0]
	assert.Equal(t, fmt.Sprintf("0x%016x", uint64(apisession.ApiSession_TypeID)), tag0.ID)
	assert.Equal(t, "ApiSession", tag0.InterfaceName)
	assert.Equal(t, "https://api.example", tag0.CanonicalURL)
	assert.Equal(t, "basic", tag0.Authentication)
	assert.True(t, tag0.OAuthRequired)
	assert.Equal(t, []string{"read", "write"}, tag0.OAuthScopes)
	assert.False(t, tag0.Unreadable)

	tag1 := body.Offered[0].Tags[1]
	assert.Equal(t, "0xfedcba9876543210", tag1.ID,
		"a high 64-bit tag id is lowercase hex with leading zeros, never a JSON number")
	assert.Empty(t, tag1.InterfaceName)
	assert.False(t, tag1.Unreadable)

	require.Len(t, body.Saved, 1)
	saved := body.Saved[0]
	assert.Equal(t, base64.RawURLEncoding.EncodeToString(prefix), saved.TokenHashPrefix)
	assert.Equal(t, "address book with a newline", saved.Label)
	assert.Equal(t, "grainObject", saved.Kind)
	assert.NotZero(t, saved.Created)
	assert.Equal(t, "grain123", saved.ProviderGrainID)
	assert.Empty(t, saved.ProviderRole)

	// An admin may list any grain's capabilities.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/capabilities", f.adminCookie))
	assert.Equal(t, http.StatusOK, rec.Code)
	// A shared non-owner may not.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/capabilities", f.bobCookie))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/grain123/capabilities", nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains/nosuchgrain/capabilities", f.aliceCookie))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// TestShellRevokeCapability covers M12-09 R1/R3: unique prefix revocation with
// audit, idempotent unknown prefix, ambiguous prefix refusal, trashed grain
// refusal, invalid base64/length 400s and authorization.
func TestShellRevokeCapability(t *testing.T) {
	f := newShellPanelFixture(t)

	token := []byte("audit-secret-token")
	prefix := saveTestCapability(t, f.db, "grain123", token, "my\nlabel", 41)
	prefixB64 := base64.RawURLEncoding.EncodeToString(prefix)

	revokePath := "/shell/api/grains/grain123/capabilities/revoke"
	post := func(cookie *http.Cookie, csrf, body string) *httptest.ResponseRecorder {
		return serveHTTP(t, f.srv, shellGrainsPost(revokePath, body, cookie, csrf))
	}

	// CSRF is required on the mutation.
	rec := post(f.aliceCookie, "", `{"tokenHashPrefix":"`+prefixB64+`"}`)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.NotEmpty(t, rec.Body.String())

	// A shared non-owner is refused and the row stays.
	rec = post(f.bobCookie, f.bobCSRF, `{"tokenHashPrefix":"`+prefixB64+`"}`)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	tx := beginTestTx(t, f.db)
	saved, err := tx.GrainSavedCapabilities("grain123")
	require.NoError(t, err)
	require.Len(t, saved, 1)
	tx.Rollback()

	// Invalid base64url, empty, padded and too-long prefixes are 400.
	for _, body := range []string{
		`{}`,
		`{"tokenHashPrefix":""}`,
		`{"tokenHashPrefix":"not base64!!"}`,
		`{"tokenHashPrefix":"AAAA="}`,
		`{"tokenHashPrefix":"` + base64.URLEncoding.EncodeToString(prefix) + `"}`,
		`{"tokenHashPrefix":"` + base64.RawURLEncoding.EncodeToString(make([]byte, 33)) + `"}`,
	} {
		rec = post(f.aliceCookie, f.aliceCSRF, body)
		assert.Equal(t, http.StatusBadRequest, rec.Code, "body %s: %s", body, rec.Body.String())
	}

	// A unique prefix revokes the row, writes the audit row and answers ok.
	rec = post(f.aliceCookie, f.aliceCSRF, `{"tokenHashPrefix":"`+prefixB64+`"}`)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var result shellRevokeCapabilityResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	assert.True(t, result.Ok)
	assert.Equal(t, "capability revoked", result.Message)

	tx = beginTestTx(t, f.db)
	saved, err = tx.GrainSavedCapabilities("grain123")
	require.NoError(t, err)
	assert.Empty(t, saved, "the row must be deleted")
	entries, err := tx.ListAudit(20)
	require.NoError(t, err)
	var found bool
	for _, e := range entries {
		if e.Action != auditActionCapabilityRevoke {
			continue
		}
		found = true
		assert.Equal(t, types.AccountID("id_alice"), e.Actor)
		assert.Equal(t, "grain123", e.Target)
		assert.Contains(t, e.Detail, "prefix="+hexOf(prefix))
		assert.Contains(t, e.Detail, "label=my label")
		assert.NotContains(t, e.Detail, string(token))
	}
	assert.True(t, found, "revoking a capability must write a capability.revoke audit row")
	tx.Rollback()

	// Repeating the revoke is an idempotent success, as is an unknown prefix.
	rec = post(f.aliceCookie, f.aliceCSRF, `{"tokenHashPrefix":"`+prefixB64+`"}`)
	require.Equal(t, http.StatusOK, rec.Code)
	result = shellRevokeCapabilityResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	assert.True(t, result.Ok)
	assert.Contains(t, result.Message, "already gone")

	unknownB64 := base64.RawURLEncoding.EncodeToString([]byte{0xde, 0xad, 0xbe, 0xef, 1, 2, 3, 4})
	rec = post(f.aliceCookie, f.aliceCSRF, `{"tokenHashPrefix":"`+unknownB64+`"}`)
	require.Equal(t, http.StatusOK, rec.Code)
	result = shellRevokeCapabilityResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	assert.True(t, result.Ok)
	assert.Contains(t, result.Message, "already gone")

	// An ambiguous one-byte prefix returns ok:false and deletes nothing.
	var tokA, tokB []byte
	seen := map[byte][]byte{}
	for i := 0; i < 2000 && tokB == nil; i++ {
		tok := []byte("ambiguous-token-" + strings.Repeat("a", i%7) +
			string(rune('A'+i%26)) + time.Now().Format("150405"))
		tok = append(tok, byte(i%256), byte(i/256))
		sum := sha256.Sum256(tok)
		if prev, ok := seen[sum[0]]; ok && !bytes.Equal(prev, tok) {
			tokA, tokB = prev, tok
			break
		}
		seen[sum[0]] = tok
	}
	require.NotNil(t, tokA, "could not find two tokens sharing a hash prefix byte")
	prefixA := saveTestCapability(t, f.db, "grain123", tokA, "A", 21)
	prefixB := saveTestCapability(t, f.db, "grain123", tokB, "B", 22)
	require.Equal(t, prefixA[:1], prefixB[:1])

	ambiguous := base64.RawURLEncoding.EncodeToString(prefixA[:1])
	rec = post(f.aliceCookie, f.aliceCSRF, `{"tokenHashPrefix":"`+ambiguous+`"}`)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	result = shellRevokeCapabilityResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	assert.False(t, result.Ok, "an ambiguous prefix must be refused")
	assert.Contains(t, result.Message, "ambiguous")
	tx = beginTestTx(t, f.db)
	saved, err = tx.GrainSavedCapabilities("grain123")
	require.NoError(t, err)
	assert.Len(t, saved, 2, "an ambiguous refusal must delete nothing")
	tx.Rollback()

	// A trashed grain is refused with 409.
	prefixAB64 := base64.RawURLEncoding.EncodeToString(prefixA)
	tx = beginTestTx(t, f.db)
	require.NoError(t, tx.TrashGrain("grain123", time.Now()))
	require.NoError(t, tx.Commit())
	rec = post(f.aliceCookie, f.aliceCSRF, `{"tokenHashPrefix":"`+prefixAB64+`"}`)
	assert.Equal(t, http.StatusConflict, rec.Code, "body: %s", rec.Body.String())
}
