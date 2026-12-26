package servermain

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
)

// standbyPanelRequest builds a root-host JSON request for the standby
// endpoints, with the session cookie and optional CSRF header.
func standbyPanelRequest(
	method, path string,
	cookie *http.Cookie,
	csrf string,
	body any,
) *http.Request {
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, "http://example.com"+path, reader)
	req.Host = "example.com"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-Tempest-CSRF", csrf)
	}
	return req
}

// TestGrainStandbyOverrideRoundTrip covers M17-11 R1: an owner reads the
// server defaults and override, stores a timeout and disable override, clears
// them again; a collaborator is refused; an admin may manage any grain.
func TestGrainStandbyOverrideRoundTrip(t *testing.T) {
	f := newShellPanelFixture(t)

	// Owner reads the initial state: no override, server defaults visible.
	rec := serveHTTP(t, f.srv,
		standbyPanelRequest(http.MethodGet, "/grain/grain123/standby", f.aliceCookie, "", nil))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var got grainStandbyResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Nil(t, got.TimeoutSeconds)
	assert.Nil(t, got.Disabled)
	assert.Equal(t, "", got.Timeout)
	assert.True(t, got.ServerEnabled)
	assert.Equal(t, "30m", got.ServerTimeout)
	assert.False(t, got.IsAdmin)
	assert.False(t, got.Sleeping)

	// Store a timeout and disable override.
	rec = serveHTTP(t, f.srv, standbyPanelRequest(
		http.MethodPost, "/grain/grain123/standby", f.aliceCookie, f.aliceCSRF,
		map[string]any{"timeout": "1h", "disabled": true},
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	got = grainStandbyResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.NotNil(t, got.TimeoutSeconds)
	assert.Equal(t, int64(3600), *got.TimeoutSeconds)
	assert.Equal(t, "1h", got.Timeout)
	require.NotNil(t, got.Disabled)
	assert.True(t, *got.Disabled)

	tx, err := f.db.Begin()
	require.NoError(t, err)
	stored, err := tx.GrainStandby("grain123")
	require.NoError(t, err)
	tx.Rollback()
	require.NotNil(t, stored.TimeoutSeconds)
	assert.Equal(t, int64(3600), *stored.TimeoutSeconds)
	require.NotNil(t, stored.Disabled)
	assert.True(t, *stored.Disabled)

	// A malformed timeout is rejected before any write.
	rec = serveHTTP(t, f.srv, standbyPanelRequest(
		http.MethodPost, "/grain/grain123/standby", f.aliceCookie, f.aliceCSRF,
		map[string]any{"timeout": "5s"},
	))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "must be between")

	// Missing CSRF is refused.
	rec = serveHTTP(t, f.srv, standbyPanelRequest(
		http.MethodPost, "/grain/grain123/standby", f.aliceCookie, "",
		map[string]any{"timeout": "", "disabled": nil},
	))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// A shared collaborator cannot read or write the override.
	rec = serveHTTP(t, f.srv,
		standbyPanelRequest(http.MethodGet, "/grain/grain123/standby", f.bobCookie, "", nil))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	rec = serveHTTP(t, f.srv, standbyPanelRequest(
		http.MethodPost, "/grain/grain123/standby", f.bobCookie, f.bobCSRF,
		map[string]any{"timeout": "", "disabled": nil},
	))
	assert.Equal(t, http.StatusForbidden, rec.Code)

	// An admin may manage any grain and sees isAdmin=true.
	rec = serveHTTP(t, f.srv,
		standbyPanelRequest(http.MethodGet, "/grain/grain123/standby", f.adminCookie, "", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	got = grainStandbyResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.True(t, got.IsAdmin)
	rec = serveHTTP(t, f.srv, standbyPanelRequest(
		http.MethodPost, "/grain/grain123/standby", f.adminCookie, f.adminCSRF,
		map[string]any{"timeout": "2h", "disabled": nil},
	))
	require.Equal(t, http.StatusOK, rec.Code)
	got = grainStandbyResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Equal(t, "2h", got.Timeout)
	assert.Nil(t, got.Disabled)

	// Clearing the override sends an empty timeout and null disabled.
	rec = serveHTTP(t, f.srv, standbyPanelRequest(
		http.MethodPost, "/grain/grain123/standby", f.aliceCookie, f.aliceCSRF,
		map[string]any{"timeout": "", "disabled": nil},
	))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	got = grainStandbyResponse{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	assert.Nil(t, got.TimeoutSeconds)
	assert.Nil(t, got.Disabled)
	assert.Equal(t, "", got.Timeout)

	// Unknown grain is 404; a missing session is 401.
	rec = serveHTTP(t, f.srv,
		standbyPanelRequest(http.MethodGet, "/grain/nosuchgrain/standby", f.aliceCookie, "", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	rec = serveHTTP(t, f.srv,
		standbyPanelRequest(http.MethodGet, "/grain/grain123/standby", nil, "", nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

// TestShellGrainListShowsSleepingState covers M17-11 R2: the grain snapshot and
// the standby status endpoint report sleeping/running state, and reading the
// state never starts or stops a container or wakes the grain.
func TestShellGrainListShowsSleepingState(t *testing.T) {
	f := newShellPanelFixture(t)

	// Mark grain123 asleep through the ordinary idle decision and give
	// grain456 a running container.
	now := time.Now()
	f.srv.standby.markRunning("grain123")
	f.srv.standby.mu.Lock()
	f.srv.standby.lastUsed["grain123"] = now.Add(-time.Hour)
	f.srv.standby.mu.Unlock()
	require.True(t, f.srv.standby.consider("grain123", now, time.Minute))
	f.srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["grain456"] = container.NewTestContainer(capnp.Client{})
	})
	f.srv.markGrainRunning("grain456")

	rec := serveHTTP(t, f.srv, shellPanelGet("/shell/api/grains", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var snap shellGrainsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &snap))
	byID := make(map[string]shellGrainDTO, len(snap.Grains))
	for _, g := range snap.Grains {
		byID[g.ID] = g
	}
	require.Contains(t, byID, "grain123")
	assert.True(t, byID["grain123"].Sleeping, "the suspended grain must be reported asleep")
	assert.False(t, byID["grain123"].Running)
	require.Contains(t, byID, "grain456")
	assert.False(t, byID["grain456"].Sleeping)
	assert.True(t, byID["grain456"].Running)

	// The polling endpoint reports only the caller's visible grains.
	rec = serveHTTP(t, f.srv, shellPanelGet("/shell/api/standby", f.aliceCookie))
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var status shellStandbyResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
	states := make(map[string]shellGrainStandbyState, len(status.Grains))
	for _, row := range status.Grains {
		states[row.ID] = row
	}
	assert.True(t, states["grain123"].Sleeping)
	assert.False(t, states["grain123"].Running)
	assert.True(t, states["grain456"].Running)
	assert.NotContains(t, states, "othergrain")

	// Reading the state did not wake the sleeping grain.
	assert.True(t, f.srv.standby.isSleeping("grain123"))
	_, running := f.srv.grainRuntimeState("grain123")
	assert.False(t, running)

	// The grain settings GET also reports the runtime state without waking it.
	rec = serveHTTP(t, f.srv,
		standbyPanelRequest(http.MethodGet, "/grain/grain123/standby", f.aliceCookie, "", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var standby grainStandbyResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &standby))
	assert.True(t, standby.Sleeping)
	assert.True(t, f.srv.standby.isSleeping("grain123"))
}

// TestAdminResourcesShowsStandbyCounts covers M17-11 R3: the admin resources
// page shows the standby policy, running/asleep counts and last sweep result,
// and marks an asleep grain's row without exposing data to non-admins.
func TestAdminResourcesShowsStandbyCounts(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)

	seedResourcesGrain(t, db, "pkg_one", "abcdefghijklmnopqrstuv", "Asleep grain")
	seedResourcesGrain(t, db, "pkg_two", "ABCDEFGHIJKLMNOPQRSTUV", "Running grain")

	// One grain asleep, one grain running.
	srv.standby.mu.Lock()
	srv.standby.sleeping["abcdefghijklmnopqrstuv"] = true
	srv.standby.mu.Unlock()
	srv.state.With(func(st *serverState) {
		st.containers.containersByGrainID["ABCDEFGHIJKLMNOPQRSTUV"] = container.NewTestContainer(capnp.Client{})
	})
	sweepAt := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	srv.standby.recordSweep(sweepAt, 1)

	rec := withCookie(t, srv, "GET", "/admin/resources", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "Grain standby")
	assert.Contains(t, body, "Standby policy")
	assert.Contains(t, body, "Idle timeout")
	assert.Contains(t, body, "30m")
	assert.Contains(t, body, "Running grains")
	assert.Contains(t, body, "Asleep grains")
	assert.Contains(t, body, "Last sweep")
	assert.Contains(t, body, sweepAt.Format(time.RFC3339))
	assert.Contains(t, body, "(suspended 1)")
	assert.Contains(t, body, "asleep")
	assert.Contains(t, body, "not yet sampled")
	// The running/asleep counts appear as list items in the standby summary.
	assert.Contains(t, body, "Running grains: 1")
	assert.Contains(t, body, "Asleep grains: 1")

	// The status column marks the asleep grain.
	row := strings.Index(body, "abcdefghijklmnopqrstuv")
	require.GreaterOrEqual(t, row, 0)
	titleSnippet := body[row : row+300]
	assert.Contains(t, titleSnippet, "<td>asleep</td>")

	// Non-admins still get 403 and never see the standby section.
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	userCookie, _ := loginDev(t, srv, "bob", "")
	rec = withCookie(t, srv, "GET", "/admin/resources", userCookie)
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.NotContains(t, rec.Body.String(), "Grain standby")
}

// TestAdminGrainsStandbyOverride covers the admin /admin/grains form: the
// page renders existing overrides and the server default, a save stores and
// audits the override, and a limits-only post preserves an existing override.
func TestAdminGrainsStandbyOverride(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)

	seedResourcesGrain(t, db, "pkg_one", "abcdefghijklmnopqrstuv", "Asleep grain")

	rec := withCookie(t, srv, "GET", "/admin/grains", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "Standby timeout")
	assert.Contains(t, body, "name=\"standbyTimeout\"")
	assert.Contains(t, body, "name=\"standbyDisabled\"")
	assert.Contains(t, body, "placeholder=\"30m\"")

	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/abcdefghijklmnopqrstuv/limits",
		url.Values{
			"memoryMax":       {""},
			"cpuMax":          {""},
			"diskQuota":       {""},
			"standbyTimeout":  {"2h"},
			"standbyDisabled": {"disabled"},
		}, adminCookie))
	assert.Equal(t, http.StatusSeeOther, rec.Code, "body: %s", rec.Body.String())

	tx, err := db.Begin()
	require.NoError(t, err)
	stored, err := tx.GrainStandby("abcdefghijklmnopqrstuv")
	require.NoError(t, err)
	tx.Rollback()
	require.NotNil(t, stored.TimeoutSeconds)
	assert.Equal(t, int64(7200), *stored.TimeoutSeconds)
	require.NotNil(t, stored.Disabled)
	assert.True(t, *stored.Disabled)

	rows := auditRows(t, db)
	require.NotEmpty(t, rows)
	assert.Contains(t, rows[len(rows)-1].Detail, "standbyTimeout=\"2h\"")
	assert.Contains(t, rows[len(rows)-1].Detail, "standbyDisabled=\"disabled\"")

	// A limits-only post leaves the standby override untouched.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/abcdefghijklmnopqrstuv/limits",
		url.Values{
			"memoryMax": {"1073741824"},
			"cpuMax":    {""},
			"diskQuota": {""},
		}, adminCookie))
	assert.Equal(t, http.StatusSeeOther, rec.Code)

	tx, err = db.Begin()
	require.NoError(t, err)
	stored, err = tx.GrainStandby("abcdefghijklmnopqrstuv")
	require.NoError(t, err)
	tx.Rollback()
	require.NotNil(t, stored.TimeoutSeconds)
	assert.Equal(t, int64(7200), *stored.TimeoutSeconds)
	require.NotNil(t, stored.Disabled)
	assert.True(t, *stored.Disabled)

	// Clearing the override from the form stores NULLs.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/abcdefghijklmnopqrstuv/limits",
		url.Values{
			"memoryMax":       {"1073741824"},
			"cpuMax":          {""},
			"diskQuota":       {""},
			"standbyTimeout":  {""},
			"standbyDisabled": {"inherit"},
		}, adminCookie))
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	tx, err = db.Begin()
	require.NoError(t, err)
	stored, err = tx.GrainStandby("abcdefghijklmnopqrstuv")
	require.NoError(t, err)
	tx.Rollback()
	assert.Nil(t, stored.TimeoutSeconds)
	assert.Nil(t, stored.Disabled)

	// An invalid timeout is refused with 400 and writes nothing.
	rec = serveHTTP(t, srv, adminForm(t, srv, "/admin/grains/abcdefghijklmnopqrstuv/limits",
		url.Values{
			"memoryMax":      {"1073741824"},
			"cpuMax":         {""},
			"diskQuota":      {""},
			"standbyTimeout": {"5s"},
		}, adminCookie))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}
