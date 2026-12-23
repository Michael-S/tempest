package servermain

// Tests for M15-02: the HTTP handler chain over a real HTTP/3 connection
// (quic-go http3.Server + http3.Transport over a loopback UDP socket). The
// fixture binds the UDP socket first so the server's RootDomain can be
// "localhost:<port>" and the URL host matches the router's Host matcher.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/quic-go/quic-go/http3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

// http3HandlerFixture is a server whose Handler() is served over real HTTP/3
// on 127.0.0.1:<port>, with RootDomain "localhost:<port>".
type http3HandlerFixture struct {
	srv         *server
	store       session.Store
	db          database.DB
	h3          *http3Server
	port        int
	rootDomain  string
	client      *http.Client
	transport   *http3.Transport
	interfaceID string
}

func newHTTP3HandlerFixture(t *testing.T, db database.DB) *http3HandlerFixture {
	t.Helper()
	conn, err := bindUDPListener(context.Background(), listenerSpec{
		Network: "udp4", Addr: "127.0.0.1:0", TLS: true, UDP: true,
	})
	require.NoError(t, err)
	port := conn.LocalAddr().(*net.UDPAddr).Port
	rootDomain := fmt.Sprintf("localhost:%d", port)

	srv, store := newTestServerWithHTTP(t, db, HTTPConfig{
		RootDomain: rootDomain,
		TLSPort:    strconv.Itoa(port),
		TLS:        true,
		DefaultTLS: true,
		HTTP3:      true,
	})

	certFile, keyFile := writeTestCert(t, t.TempDir())
	base, err := tlsConfig(certFile, keyFile)
	require.NoError(t, err)
	h3 := newHTTP3Server(srv.Handler(), http3TLSConfig(base), conn, srv.closeEventStreams)
	go func() { _ = serveHTTP3(context.Background(), testLogger(), h3) }()

	client, tr := http3TestClient()
	t.Cleanup(func() { _ = tr.Close() })
	t.Cleanup(func() { _ = h3.Close() })
	t.Cleanup(func() { _ = db.Close() })

	return &http3HandlerFixture{
		srv:        srv,
		store:      store,
		db:         db,
		h3:         h3,
		port:       port,
		rootDomain: rootDomain,
		client:     client,
		transport:  tr,
	}
}

func (f *http3HandlerFixture) url(path string) string {
	return fmt.Sprintf("https://%s%s", f.rootDomain, path)
}

// interfaceRequests returns the request and response-byte counters for one
// interface category from the server's metrics.
func interfaceRequests(srv *server, cat interfaceCategory) (requests, responseBytes uint64) {
	snap := srv.interfaceMetrics.snapshot()
	for _, c := range snap.Categories {
		if c.Interface == string(cat) {
			return c.Requests, c.ResponseBytes
		}
	}
	return 0, 0
}

func TestHTTP3RejectsCapnpWebsocket(t *testing.T) {
	db, _ := openTestDBFile(t)
	f := newHTTP3HandlerFixture(t, db)

	tx := beginTestTx(t, db)
	_, beforeTotal, err := tx.ListAccounts("", 10, 0)
	require.NoError(t, err)
	require.Equal(t, 0, beforeTotal)

	resp, err := f.client.Get(f.url("/_capnp-api"))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Equal(t, "HTTP/3.0", resp.Proto)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Contains(t, string(body),
		"the capnp API websocket requires HTTP/1.1 or HTTP/2 over TCP; do not use HTTP/3 for /_capnp-api")
	assert.Empty(t, resp.Header.Values("Set-Cookie"), "a rejected HTTP/3 upgrade must not mint a session cookie")

	tx2 := beginTestTx(t, db)
	_, afterTotal, err := tx2.ListAccounts("", 10, 0)
	require.NoError(t, err)
	assert.Equal(t, 0, afterTotal, "no guest account may be created for an HTTP/3 capnp request")
}

func TestHTTP3SSEStream(t *testing.T) {
	db, _ := openTestDBFile(t)
	tx := beginTestTx(t, db)
	aliceCred := addTestAccountWithCredential(t, tx, "id_alice", types.RoleUser)
	require.NoError(t, tx.Commit())

	f := newHTTP3HandlerFixture(t, db)
	cookie := addLiveSession(t, f.srv, f.store, aliceCred)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url("/shell/api/events"), nil)
	require.NoError(t, err)
	req.AddCookie(cookie)
	resp, err := f.client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "HTTP/3.0", resp.Proto)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	assert.Equal(t, "no-cache", resp.Header.Get("Cache-Control"))

	sid := shellPowerboxSessionFor(t, f.store, cookie).SessionID
	token := registerShellTestOffer(t, f.srv, "id_alice", sid,
		capnp.ErrorClient(assert.AnError), []bool{true},
		"a document", "can edit", "a shared document", []uint64{7})
	f.srv.powerbox.deliverOffer(context.Background(), token, powerboxBindings{
		accountID: "id_alice",
		grainID:   "grain123",
		sessionID: session.IDKey(sid),
	}, f.srv.log)

	reader := bufio.NewReader(resp.Body)
	var dataLine string
	for {
		line, err := reader.ReadString('\n')
		require.NoError(t, err, "the server never wrote an SSE frame over HTTP/3")
		if strings.HasPrefix(line, "data: ") {
			dataLine = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			break
		}
	}
	var got shellPowerboxOfferDTO
	require.NoError(t, json.Unmarshal([]byte(dataLine), &got), "data: %s", dataLine)
	assert.Equal(t, token, got.Token)
	assert.Equal(t, "grain123", got.GrainID)

	// Closing the event-stream hook ends the handler promptly over HTTP/3 too.
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, resp.Body)
		done <- err
	}()
	start := time.Now()
	f.srv.closeEventStreams()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP/3 SSE stream did not end after closeEventStreams")
	}
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestHTTP3MiddlewareCompatibility(t *testing.T) {
	t.Run("composed chain headers and metrics", func(t *testing.T) {
		db, _ := openTestDBFile(t)
		f := newHTTP3HandlerFixture(t, db)

		beforeReq, beforeBytes := interfaceRequests(f.srv, interfaceShell)
		resp, err := f.client.Get(f.url("/"))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "HTTP/3.0", resp.Proto)
		assert.Contains(t, resp.Header.Get("Content-Type"), "text/html")
		assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
		assert.Equal(t, "max-age=31536000; includeSubDomains", resp.Header.Get("Strict-Transport-Security"))
		assert.Equal(t, fmt.Sprintf("h3=\":%d\"; ma=86400", f.port), resp.Header.Get("Alt-Svc"))
		_, _ = io.Copy(io.Discard, resp.Body)

		afterReq, afterBytes := interfaceRequests(f.srv, interfaceShell)
		assert.Greater(t, afterReq, beforeReq, "interface metrics must count HTTP/3 requests")
		assert.Greater(t, afterBytes, beforeBytes, "interface metrics must count HTTP/3 response bytes")
	})

	t.Run("foreign host rejected", func(t *testing.T) {
		db, _ := openTestDBFile(t)
		f := newHTTP3HandlerFixture(t, db)

		req, err := http.NewRequest(http.MethodGet, f.url("/"), nil)
		require.NoError(t, err)
		req.Host = "evil.example"
		resp, err := f.client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		assert.Equal(t, "max-age=31536000; includeSubDomains", resp.Header.Get("Strict-Transport-Security"),
			"security headers still wrap a rejected host")
	})

	t.Run("foreign origin on root mutation rejected", func(t *testing.T) {
		db, _ := openTestDBFile(t)
		f := newHTTP3HandlerFixture(t, db)

		req, err := http.NewRequest(http.MethodPost, f.url("/login/dev"),
			strings.NewReader("name=carol"))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://evil.example")
		resp, err := f.client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
		body, _ := io.ReadAll(resp.Body)
		assert.Contains(t, string(body), "cross-site request rejected")
	})

	t.Run("secure session cookie and body read", func(t *testing.T) {
		db, _ := openTestDBFile(t)
		f := newHTTP3HandlerFixture(t, db)
		noRedirect := *f.client
		noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}

		resp, err := noRedirect.Post(f.url("/login/dev"), "application/x-www-form-urlencoded",
			strings.NewReader("name=carol"))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusSeeOther, resp.StatusCode)
		assert.Equal(t, "HTTP/3.0", resp.Proto)
		cookies := resp.Cookies()
		require.NotEmpty(t, cookies, "login must set a session cookie")
		assert.True(t, cookies[0].Secure, "a cookie set over HTTP/3 is Secure because req.TLS is set")
	})

	t.Run("stalled body is bounded over HTTP/3", func(t *testing.T) {
		old := requestBodyReadTimeout
		requestBodyReadTimeout = 100 * time.Millisecond
		t.Cleanup(func() { requestBodyReadTimeout = old })

		db, _ := openTestDBFile(t)
		f := newHTTP3HandlerFixture(t, db)

		pr, pw := io.Pipe()
		req, err := http.NewRequest(http.MethodPost, f.url("/login/dev"), pr)
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.ContentLength = 100
		done := make(chan struct{})
		go func() {
			defer close(done)
			resp, err := f.client.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}()
		_, err = pw.Write([]byte("x"))
		require.NoError(t, err)

		select {
		case <-done:
			// The server gave up on the stalled body at the short deadline and
			// answered, exactly like the TCP test in bodytimeout_test.go.
		case <-time.After(3 * time.Second):
			t.Fatal("stalled HTTP/3 request body did not hit the read deadline; the deadline was not applied")
		}
		_ = pw.Close()
	})

	t.Run("wrappers Flush Hijack Unwrap stripSetCookie and deadline", func(t *testing.T) {
		var m interfaceMetrics
		var handlerErr error
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := &interfaceResponseWriter{ResponseWriter: w, m: &m, cat: interfaceOther}
			rc := http.NewResponseController(rw)
			deadlineErr := ""
			if err := rc.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				deadlineErr = err.Error()
			} else if err := rc.SetReadDeadline(time.Time{}); err != nil {
				deadlineErr = err.Error()
			}
			_, _, hijackErr := rw.Hijack()
			hijackMsg := ""
			if hijackErr == nil {
				hijackMsg = "nil"
			} else {
				hijackMsg = hijackErr.Error()
			}

			sw := &stripSetCookieWriter{ResponseWriter: rw}
			sw.Header().Set("Content-Type", "application/json")
			sw.Header().Set("Set-Cookie", "leak=1")
			sw.WriteHeader(http.StatusOK)
			sw.Flush()
			payload := map[string]string{"deadlineErr": deadlineErr, "hijackErr": hijackMsg}
			if err := json.NewEncoder(sw).Encode(payload); err != nil {
				handlerErr = err
			}
		})

		h3, port := startTestHTTP3Server(t, handler)
		defer func() { _ = h3.Close() }()
		client, tr := http3TestClient()
		defer func() { _ = tr.Close() }()

		resp, err := client.Get(fmt.Sprintf("https://127.0.0.1:%d/", port))
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "HTTP/3.0", resp.Proto)
		assert.Empty(t, resp.Header.Values("Set-Cookie"),
			"stripSetCookieWriter must remove Set-Cookie before headers commit over HTTP/3")

		var payload map[string]string
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload), "handler error: %v", handlerErr)
		assert.Empty(t, payload["deadlineErr"], "quic-go's HTTP/3 writer supports SetReadDeadline")
		assert.NotEmpty(t, payload["hijackErr"])
		assert.NotEqual(t, "nil", payload["hijackErr"], "HTTP/3 has no hijacking; Hijack must return an error")

		snap := m.snapshot()
		var gotResponseBytes uint64
		for _, c := range snap.Categories {
			if c.Interface == string(interfaceOther) {
				gotResponseBytes = c.ResponseBytes
			}
		}
		assert.Greater(t, gotResponseBytes, uint64(0),
			"interfaceResponseWriter must count HTTP/3 response bytes")
	})
}
