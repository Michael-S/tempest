package servermain

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHealthEndpoint covers M5-05a R4: GET /health answers 200 with
// {"status":"ok"} while the database is open, and 503 with
// {"status":"unavailable"} once the database is closed.
func TestHealthEndpoint(t *testing.T) {
	t.Parallel()

	db := openTestDB(t)
	srv, _ := newTestServerWithHTTP(t, db, HTTPConfig{RootDomain: "example.com"})

	rec := serveHTTP(t, srv, httptest.NewRequest("GET", "http://example.com/health", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())

	require.NoError(t, db.Close())

	rec = serveHTTP(t, srv, httptest.NewRequest("GET", "http://example.com/health", nil))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"status":"unavailable"}`, rec.Body.String())
}
