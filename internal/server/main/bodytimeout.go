package servermain

import (
	"errors"
	"net/http"
	"time"
)

// Read deadlines for request bodies (M13-08).
//
// The HTTP listeners deliberately leave http.Server.ReadTimeout and
// WriteTimeout at 0 so streaming uploads and downloads are not cut off
// (listeners.go). A handler that reads a request body is still bounded: a
// client that sends headers and then trickles (or stops sending) bytes must
// not pin a handler goroutine forever. This middleware sets a per-request
// read deadline on the connection for requests that can carry a body, and
// clears it afterwards so keep-alive connections are unaffected.
//
// These are variables so tests can shorten them; production never reassigns
// them.
var (
	// requestBodyReadTimeout bounds an ordinary request body (JSON POSTs, form
	// submissions, uploads of icons and packages).
	requestBodyReadTimeout = 60 * time.Second

	// restoreBodyReadTimeout is the longer budget for POST /grain/restore,
	// which streams archives up to maxRestoreArchiveBytes (2 GiB). A slow but
	// real restore of a multi-gigabyte backup must still be viable.
	restoreBodyReadTimeout = 15 * time.Minute

	// packageUploadBodyReadTimeout is the longer budget for POST
	// /shell/api/packages/install, which uploads a .spk up to the 200 MiB
	// installURLMaxSize cap. Like restore, a slow but real upload over a
	// self-hosted link must still be viable.
	packageUploadBodyReadTimeout = 15 * time.Minute
)

// restoreMaxConcurrent bounds concurrent POST /grain/restore uploads so a
// small number of requests cannot fill the temp filesystem with
// maxRestoreArchiveBytes files. A request over the limit is refused with 429
// before its body is read, so it creates no temp file and no grain.
const restoreMaxConcurrent = 2

// bodyReadDeadline sets a read deadline on the connection for requests that
// carry a body. It is wired inside checkExternalHost in Handler() so rejected
// Hosts never allocate a deadline.
//
// Only requests that can carry a body get a deadline: GET, HEAD and OPTIONS,
// and requests with no body (nil, http.NoBody or a known zero length), are
// left alone, so page loads, SSE streams and websocket upgrades are
// unaffected. An unknown length (ContentLength == -1, chunked) still gets the
// deadline.
//
// The deadline is cleared when the handler returns: a keep-alive connection
// must not keep a past deadline for its next request. ResponseWriter
// implementations without deadline support (httptest.ResponseRecorder) return
// http.ErrNotSupported, which is ignored so handler unit tests keep working.
func (s *server) bodyReadDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !requestCanCarryBody(req) {
			next.ServeHTTP(w, req)
			return
		}
		rc := http.NewResponseController(w)
		if err := rc.SetReadDeadline(time.Now().Add(requestBodyReadTimeout)); err == nil {
			defer func() { _ = rc.SetReadDeadline(time.Time{}) }()
		} else if !errors.Is(err, http.ErrNotSupported) {
			s.log.Debug("body read deadline not supported",
				"error", err,
				"path", req.URL.Path,
			)
		}
		next.ServeHTTP(w, req)
	})
}

// requestCanCarryBody reports whether req may have a body to read. Read-only
// methods are skipped, and so are requests whose Body is absent or known to
// be empty. A chunked request (ContentLength == -1) can carry a body and is
// included.
func requestCanCarryBody(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	if req.Body == nil || req.Body == http.NoBody || req.ContentLength == 0 {
		return false
	}
	return true
}

// setBodyReadDeadline overrides the middleware's ordinary body deadline with
// d for the duration of a long upload (restore, package upload) and returns
// the function that clears it. Like bodyReadDeadline, a writer that does not
// support deadlines (httptest.ResponseRecorder) is ignored.
func (s *server) setBodyReadDeadline(w http.ResponseWriter, d time.Duration) (clear func()) {
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(d)); err == nil {
		return func() { _ = rc.SetReadDeadline(time.Time{}) }
	} else if !errors.Is(err, http.ErrNotSupported) {
		s.log.Debug("body read deadline not supported", "error", err)
	}
	return func() {}
}

// setRestoreBodyDeadline overrides the middleware's ordinary body deadline
// with restoreBodyReadTimeout for the duration of a restore upload.
func (s *server) setRestoreBodyDeadline(w http.ResponseWriter) (clear func()) {
	return s.setBodyReadDeadline(w, restoreBodyReadTimeout)
}
