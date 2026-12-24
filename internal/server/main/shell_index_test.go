package servermain

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/server/embed"
)

// TestShellIndexServesJSDocument covers M12-22 R1: GET / and GET /index.html
// serve the JavaScript shell document with text/html and Cache-Control:
// no-cache; the remaining embedded assets still come from the file server.
func TestShellIndexServesJSDocument(t *testing.T) {
	t.Parallel()

	db := openTestDB(t)
	jsDoc, err := embed.Content.ReadFile("index.html")
	require.NoError(t, err)
	require.Contains(t, string(jsDoc), `<script type="module" src="shell/main.js"></script>`)
	// M16-01: the document declares its language and a responsive viewport.
	require.Contains(t, string(jsDoc), `<html lang="en">`)
	require.Contains(t, string(jsDoc), `<meta name="viewport" content="width=device-width, initial-scale=1">`)

	srv, _ := newTestServerWithHTTP(t, db, HTTPConfig{RootDomain: "example.com"})
	for _, path := range []string{"/", "/index.html"} {
		req := httptest.NewRequest("GET", "http://example.com"+path, nil)
		rec := serveHTTP(t, srv, req)
		assert.Equal(t, http.StatusOK, rec.Code, path)
		assert.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"), path)
		assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"), path)
		assert.Equal(t, string(jsDoc), rec.Body.String(), path)
	}

	for _, tc := range []struct {
		path        string
		contentType string
		want        string
	}{
		{path: "/style.css", contentType: "text/css", want: "--sandstorm-purple"},
		{path: "/shell/main.js", contentType: "javascript", want: "export function boot"},
	} {
		req := httptest.NewRequest("GET", "http://example.com"+tc.path, nil)
		rec := serveHTTP(t, srv, req)
		assert.Equal(t, http.StatusOK, rec.Code, tc.path)
		assert.Contains(t, rec.Header().Get("Content-Type"), tc.contentType, tc.path)
		assert.Contains(t, rec.Body.String(), tc.want, tc.path)
	}
}
