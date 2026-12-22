package servermain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

func testBodyServer() *server {
	return &server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// TestBodyReadDeadlineAbortsSlowBody sends headers and one byte, then stops
// sending: the handler's read must fail when the short test deadline expires,
// not block forever.
func TestBodyReadDeadlineAbortsSlowBody(t *testing.T) {
	old := requestBodyReadTimeout
	requestBodyReadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { requestBodyReadTimeout = old })

	srv := testBodyServer()
	readErr := make(chan error, 1)
	h := srv.bodyReadDeadline(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		readErr <- err
		if err != nil {
			http.Error(w, "body read failed", http.StatusRequestTimeout)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	ts := httptest.NewServer(h)
	defer ts.Close()

	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/upload", pr)
	require.NoError(t, err)
	req.ContentLength = 100

	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := ts.Client().Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	_, err = pw.Write([]byte("x"))
	require.NoError(t, err)

	select {
	case err := <-readErr:
		assert.Error(t, err, "the stalled body read must fail at the deadline")
	case <-time.After(3 * time.Second):
		t.Fatal("handler read did not time out; the deadline was not applied")
	}
	_ = pw.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("client request did not finish after the handler gave up")
	}
}

// TestBodyReadDeadlineAllowsNormalBody checks the middleware does not disturb
// ordinary requests: a short POST body reaches the handler, a GET passes
// through with no deadline support needed, and httptest.ResponseRecorder
// (which cannot SetReadDeadline) still works.
func TestBodyReadDeadlineAllowsNormalBody(t *testing.T) {
	srv := testBodyServer()
	next := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(req.Method + ":" + string(body)))
	})
	h := srv.bodyReadDeadline(next)

	// A real connection: a small body completes.
	ts := httptest.NewServer(h)
	defer ts.Close()

	resp, err := ts.Client().Post(ts.URL+"/submit", "text/plain", strings.NewReader("hello"))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "POST:hello", string(body))

	// A GET is not given a deadline and passes through.
	resp, err = ts.Client().Get(ts.URL + "/page")
	require.NoError(t, err)
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "GET:", string(body))

	// ResponseRecorder has no deadline support; the ErrNotSupported from
	// SetReadDeadline must be ignored, not turned into a failed request.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader("recorded"))
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "POST:recorded", rec.Body.String())
}

// recordingDeadlineWriter records SetReadDeadline calls so a test can assert
// the middleware sets a deadline and clears it after the handler returns.
type recordingDeadlineWriter struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *recordingDeadlineWriter) SetReadDeadline(t time.Time) error {
	w.deadlines = append(w.deadlines, t)
	return nil
}

// TestBodyReadDeadlineClearsAfterHandler asserts the middleware sets a
// deadline before the handler runs and clears it to the zero time afterwards,
// so a keep-alive connection does not keep a past deadline.
func TestBodyReadDeadlineClearsAfterHandler(t *testing.T) {
	srv := testBodyServer()
	h := srv.bodyReadDeadline(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.ReadAll(req.Body)
	}))
	rec := &recordingDeadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	req := httptest.NewRequest(http.MethodPost, "/submit", strings.NewReader("body"))
	h.ServeHTTP(rec, req)

	require.Len(t, rec.deadlines, 2, "the middleware sets a deadline and clears it")
	assert.False(t, rec.deadlines[0].IsZero(), "a real deadline is set before the handler")
	assert.True(t, rec.deadlines[1].IsZero(), "the deadline is cleared after the handler")
}

// TestHandlerAppliesBodyReadDeadline checks the middleware is wired into the
// real handler chain: a root-host JSON POST that stalls mid-body is cut off at
// requestBodyReadTimeout and the handler reports its own decode failure.
func TestHandlerAppliesBodyReadDeadline(t *testing.T) {
	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 1)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)

	old := requestBodyReadTimeout
	requestBodyReadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { requestBodyReadTimeout = old })

	cookie := addLiveSession(t, srv, store, cred)
	csrf := csrfFor(t, srv, cookie)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body := `{"address":"alice@example.com"}`
	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/shell/api/login/email", pr)
	require.NoError(t, err)
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tempest-CSRF", csrf)
	req.AddCookie(cookie)
	req.ContentLength = int64(len(body))

	type result struct {
		status int
		body   string
		err    error
	}
	resCh := make(chan result, 1)
	go func() {
		resp, err := ts.Client().Do(req)
		if err != nil {
			resCh <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, readErr := io.ReadAll(resp.Body)
		resCh <- result{status: resp.StatusCode, body: string(b), err: readErr}
	}()

	_, err = pw.Write([]byte(body[:len(body)-1]))
	require.NoError(t, err)
	time.Sleep(400 * time.Millisecond)
	_, err = pw.Write([]byte(body[len(body)-1:]))
	require.NoError(t, err)
	require.NoError(t, pw.Close())

	select {
	case res := <-resCh:
		require.NoError(t, res.err)
		assert.Equal(t, http.StatusBadRequest, res.status, res.body)
		assert.Contains(t, res.body, "invalid request body")
	case <-time.After(10 * time.Second):
		t.Fatal("request did not finish")
	}
}

// TestRestoreOverridesBodyDeadline runs a restore upload over a real
// connection with the middleware's ordinary deadline shorter than the pause
// between two halves of the body: only the restore override keeps the read
// alive until the archive is complete.
func TestRestoreOverridesBodyDeadline(t *testing.T) {
	assert.Greater(t, restoreBodyReadTimeout, requestBodyReadTimeout,
		"restore needs a longer budget than an ordinary JSON body")

	db := openTestDB(t)
	cred := seedRestoreApp(t, db, 1)
	redirectGrainsDir(t)
	redirectTempDir(t)
	srv, store := newTestServer(t, db)

	oldShort, oldRestore := requestBodyReadTimeout, restoreBodyReadTimeout
	requestBodyReadTimeout = 100 * time.Millisecond
	restoreBodyReadTimeout = 5 * time.Second
	t.Cleanup(func() {
		requestBodyReadTimeout, restoreBodyReadTimeout = oldShort, oldRestore
	})

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	archive := validBackupZip(t, "Trickled grain", 1, map[string]string{"data": "trickled"})
	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/grain/restore", pr)
	require.NoError(t, err)
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/zip")
	req.AddCookie(addLiveSession(t, srv, store, cred))
	req.ContentLength = int64(len(archive))

	type result struct {
		status int
		body   string
		err    error
	}
	resCh := make(chan result, 1)
	go func() {
		resp, err := ts.Client().Do(req)
		if err != nil {
			resCh <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, readErr := io.ReadAll(resp.Body)
		resCh <- result{status: resp.StatusCode, body: string(body), err: readErr}
	}()

	half := len(archive) / 2
	_, err = pw.Write(archive[:half])
	require.NoError(t, err)
	// Wait well past the middleware's 100ms deadline. The restore handler's
	// 5s override is what keeps the connection readable.
	time.Sleep(500 * time.Millisecond)
	_, err = pw.Write(archive[half:])
	require.NoError(t, err)
	require.NoError(t, pw.Close())

	select {
	case res := <-resCh:
		require.NoError(t, res.err)
		assert.Equal(t, http.StatusCreated, res.status, res.body)
	case <-time.After(10 * time.Second):
		t.Fatal("restore request did not finish")
	}
}

// TestPackageUploadOverridesBodyDeadline runs a package upload over a real
// connection with the middleware's ordinary deadline shorter than the pause
// between two halves of the body: only the package-upload override keeps the
// read alive until the .spk is complete.
func TestPackageUploadOverridesBodyDeadline(t *testing.T) {
	assert.Greater(t, packageUploadBodyReadTimeout, requestBodyReadTimeout,
		"a package upload needs a longer budget than an ordinary JSON body")

	overrideDataDirs(t)
	db := openTestDB(t)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice", "alice")
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)

	oldShort, oldUpload := requestBodyReadTimeout, packageUploadBodyReadTimeout
	requestBodyReadTimeout = 100 * time.Millisecond
	packageUploadBodyReadTimeout = 5 * time.Second
	t.Cleanup(func() {
		requestBodyReadTimeout, packageUploadBodyReadTimeout = oldShort, oldUpload
	})

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	spkBytes, wantAppID := shellTestSPKBytes(t, "Slow Upload App", 1)
	sum := sha256.Sum256(spkBytes)
	wantPkgID := hex.EncodeToString(sum[:16])

	cookie := addLiveSession(t, srv, store, devCred("alice"))
	csrf := csrfFor(t, srv, cookie)

	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/shell/api/packages/install", pr)
	require.NoError(t, err)
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Tempest-CSRF", csrf)
	req.AddCookie(cookie)
	req.ContentLength = int64(len(spkBytes))

	type result struct {
		status int
		body   string
		err    error
	}
	resCh := make(chan result, 1)
	go func() {
		resp, err := ts.Client().Do(req)
		if err != nil {
			resCh <- result{err: err}
			return
		}
		defer resp.Body.Close()
		body, readErr := io.ReadAll(resp.Body)
		resCh <- result{status: resp.StatusCode, body: string(body), err: readErr}
	}()

	half := len(spkBytes) / 2
	_, err = pw.Write(spkBytes[:half])
	require.NoError(t, err)
	// Wait well past the middleware's 100ms deadline. The upload handler's
	// 5s override is what keeps the connection readable.
	time.Sleep(500 * time.Millisecond)
	_, err = pw.Write(spkBytes[half:])
	require.NoError(t, err)
	require.NoError(t, pw.Close())

	select {
	case res := <-resCh:
		require.NoError(t, res.err)
		require.Equal(t, http.StatusOK, res.status, res.body)
		var resp shellInstallPackageResponse
		require.NoError(t, json.Unmarshal([]byte(res.body), &resp))
		assert.Equal(t, wantPkgID, resp.PackageID)
		assert.Equal(t, wantAppID, resp.AppID)
	case <-time.After(10 * time.Second):
		t.Fatal("package upload request did not finish")
	}

	tx, err := db.Begin()
	require.NoError(t, err)
	pkg, ready, err := tx.PackageByID(types.ID[database.Package](wantPkgID))
	require.NoError(t, err)
	assert.True(t, ready, "the installed package must be ready")
	assert.Equal(t, types.AccountID("id_alice"), pkg.Owner)
	require.NoError(t, tx.Rollback())
}
