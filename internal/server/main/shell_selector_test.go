package servermain

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/server/embed"
)

// TestShellSelector covers M12-01 R7: GET / and GET /index.html serve the
// wasm loader by default and the JS shell document when HTTPConfig.Shell is
// "js"; the remaining embedded assets still come from the file server.
func TestShellSelector(t *testing.T) {
	t.Parallel()

	db := openTestDB(t)
	wasmDoc, err := embed.Content.ReadFile("index.html")
	require.NoError(t, err)
	jsDoc, err := embed.Content.ReadFile("index-js.html")
	require.NoError(t, err)

	for _, tc := range []struct {
		name     string
		shell    string
		wantBody []byte
	}{
		{name: "default wasm", shell: "", wantBody: wasmDoc},
		{name: "wasm", shell: "wasm", wantBody: wasmDoc},
		{name: "js", shell: "js", wantBody: jsDoc},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newTestServerWithHTTP(t, db, HTTPConfig{
				RootDomain: "example.com",
				Shell:      tc.shell,
			})
			for _, path := range []string{"/", "/index.html"} {
				req := httptest.NewRequest("GET", "http://example.com"+path, nil)
				rec := serveHTTP(t, srv, req)
				assert.Equal(t, http.StatusOK, rec.Code, path)
				assert.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"), path)
				assert.Equal(t, "no-cache", rec.Header().Get("Cache-Control"), path)
				assert.Equal(t, string(tc.wantBody), rec.Body.String(), path)
			}
		})
	}

	t.Run("assets still served", func(t *testing.T) {
		srv, _ := newTestServerWithHTTP(t, db, HTTPConfig{
			RootDomain: "example.com",
			Shell:      "js",
		})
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
	})
}

// TestHTTPConfigShellFromEnv covers M12-01 R7's WEBUI_SHELL parsing.
func TestHTTPConfigShellFromEnv(t *testing.T) {
	lg := slog.New(slog.NewTextHandler(io.Discard, nil))
	src := fakeSource{"BASE_URL": "https://example.com"}

	for _, tc := range []struct {
		name string
		env  string
		want string
	}{
		{name: "unset", env: "", want: "wasm"},
		{name: "empty", env: "  ", want: "wasm"},
		{name: "js", env: "js", want: "js"},
		{name: "JS trimmed", env: " JS ", want: "js"},
		{name: "invalid", env: "vue", want: "wasm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WEBUI_SHELL", tc.env)
			cfg := HTTPConfigFromSettings(lg, src)
			assert.Equal(t, tc.want, cfg.Shell)
			if strings.HasPrefix(tc.name, "invalid") {
				assert.Equal(t, "wasm", cfg.Shell)
			}
		})
	}
}
