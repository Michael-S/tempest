package servermain

import (
	"bytes"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// failingResponseWriter fails every body write, simulating a client that went
// away mid-render.
type failingResponseWriter struct {
	http.ResponseWriter
	err error
}

func (w failingResponseWriter) Write([]byte) (int, error) { return 0, w.err }

// TestRenderHTMLLogsExecuteError proves the M10-13 handling of template
// rendering failures: the status is already committed, so the error must be
// logged rather than silently truncating the page.
func TestRenderHTMLLogsExecuteError(t *testing.T) {
	t.Run("write failure", func(t *testing.T) {
		var logBuf bytes.Buffer
		s := &server{log: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
		tmpl := template.Must(template.New("page").Parse("hello"))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		w := failingResponseWriter{ResponseWriter: rec, err: errors.New("write failed")}

		s.renderHTML(req, w, http.StatusOK, tmpl, nil)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		logged := logBuf.String()
		if !strings.Contains(logged, "rendering page") || !strings.Contains(logged, "write failed") {
			t.Fatalf("expected a logged render error containing the write failure, got %q", logged)
		}
	})

	t.Run("execute failure", func(t *testing.T) {
		var logBuf bytes.Buffer
		s := &server{log: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
		tmpl := template.Must(template.New("page").Parse("{{.Missing}}"))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)

		s.renderHTML(req, rec, http.StatusOK, tmpl, struct{}{})

		logged := logBuf.String()
		if !strings.Contains(logged, "rendering page") || !strings.Contains(logged, "Missing") {
			t.Fatalf("expected a logged execute error, got %q", logged)
		}
	})
}
