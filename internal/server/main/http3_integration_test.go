package servermain

// Tests for M15-03: end-to-end HTTP/3 coverage over a real UDP socket and a
// real TLS handshake (no httptest), plus certificate rotation through the
// shared certificate manager.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/quic-go/quic-go/http3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/embed"
	"zenhack.net/go/tempest/internal/server/session"
	certtls "zenhack.net/go/tempest/internal/server/tls"
)

// TestHTTP3IntegrationJourney drives the real server handler over HTTP/3 and
// walks the paths a browser or client uses: shell page, login cookie, an
// authenticated JSON route, a POST with a body, a large static response,
// rejected host/origin requests, the rejected capnp websocket upgrade, an SSE
// stream, and graceful shutdown with that stream still open.
func TestHTTP3IntegrationJourney(t *testing.T) {
	db, _ := openTestDBFile(t)
	f := newHTTP3HandlerFixture(t, db)

	// The root shell page arrives over HTTP/3 with the security headers and
	// the Alt-Svc advertisement from M15-02.
	resp, err := f.client.Get(f.url("/"))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "HTTP/3.0", resp.Proto)
	assert.Contains(t, resp.Header.Get("Content-Type"), "text/html")
	assert.Equal(t, "max-age=31536000; includeSubDomains", resp.Header.Get("Strict-Transport-Security"))
	assert.Equal(t, fmt.Sprintf(`h3=":%d"; ma=86400`, f.port), resp.Header.Get("Alt-Svc"))
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Contains(t, strings.ToLower(string(body)), "<html")

	// A dev login over HTTP/3 sets a Secure session cookie.
	noRedirect := *f.client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err = noRedirect.Post(f.url("/login/dev"), "application/x-www-form-urlencoded",
		strings.NewReader("name=alice"))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode)
	assert.Equal(t, "HTTP/3.0", resp.Proto)
	cookies := resp.Cookies()
	require.NotEmpty(t, cookies, "login over HTTP/3 must set a session cookie")
	cookie := cookies[0]
	assert.True(t, cookie.Secure, "the session cookie over HTTP/3 is Secure because req.TLS is set")

	// The cookie authorizes an authenticated route over HTTP/3.
	req, err := http.NewRequest(http.MethodGet, f.url("/account/profile"), nil)
	require.NoError(t, err)
	req.AddCookie(cookie)
	resp, err = f.client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "HTTP/3.0", resp.Proto)
	assert.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	var profile accountProfileJSON
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&profile))
	require.NoError(t, resp.Body.Close())

	// A POST with a request body succeeds and its response decodes cleanly.
	req, err = http.NewRequest(http.MethodPost, f.url("/account/profile"),
		strings.NewReader(`{"displayName":"Alice Integration","handle":"alice_int"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	resp, err = f.client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, "POST over HTTP/3 must succeed with a request body")
	assert.Equal(t, "HTTP/3.0", resp.Proto)
	var updated accountProfileJSON
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&updated))
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "Alice Integration", updated.DisplayName)
	assert.Equal(t, "alice_int", updated.Handle)

	// A moderately sized response streams back in full without buffering
	// errors (the shell's state.js asset is ~90 KB).
	resp, err = f.client.Get(f.url("/shell/state.js"))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "HTTP/3.0", resp.Proto)
	assert.Contains(t, resp.Header.Get("Content-Type"), "javascript")
	assetBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	wantAsset, err := embed.Content.ReadFile("shell/state.js")
	require.NoError(t, err)
	assert.Greater(t, len(assetBody), 50_000, "the test response must be moderately sized")
	assert.True(t, bytes.Equal(wantAsset, assetBody),
		"the streamed HTTP/3 response body differs from the embedded asset (%d vs %d bytes)",
		len(assetBody), len(wantAsset))

	// A foreign Host is rejected exactly as over TCP.
	req, err = http.NewRequest(http.MethodGet, f.url("/"), nil)
	require.NoError(t, err)
	req.Host = "evil.example"
	resp, err = f.client.Do(req)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	_ = resp.Body.Close()

	// A foreign Origin on a root-host POST is rejected and does not mutate.
	req, err = http.NewRequest(http.MethodPost, f.url("/account/profile"),
		strings.NewReader(`{"displayName":"Mallory"}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(cookie)
	resp, err = f.client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	rejectBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Contains(t, string(rejectBody), "cross-site request rejected")
	req, err = http.NewRequest(http.MethodGet, f.url("/account/profile"), nil)
	require.NoError(t, err)
	req.AddCookie(cookie)
	resp, err = f.client.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var afterReject accountProfileJSON
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&afterReject))
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "Alice Integration", afterReject.DisplayName,
		"a rejected foreign-Origin POST must not mutate the profile")

	// The capnp websocket upgrade is refused with M15-02's 400 before any
	// session side effect, even as a POST over HTTP/3.
	tx := beginTestTx(t, db)
	_, beforeAccounts, err := tx.ListAccounts("", 10, 0)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	resp, err = f.client.Post(f.url("/_capnp-api"), "application/octet-stream",
		strings.NewReader("upgrade"))
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Equal(t, "HTTP/3.0", resp.Proto)
	capnpBody, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Contains(t, string(capnpBody),
		"the capnp API websocket requires HTTP/1.1 or HTTP/2 over TCP; do not use HTTP/3 for /_capnp-api")
	assert.Empty(t, resp.Header.Values("Set-Cookie"), "a rejected HTTP/3 upgrade must not mint a cookie")

	tx2 := beginTestTx(t, db)
	_, afterAccounts, err := tx2.ListAccounts("", 10, 0)
	require.NoError(t, err)
	require.NoError(t, tx2.Commit())
	assert.Equal(t, beforeAccounts, afterAccounts,
		"a rejected HTTP/3 capnp upgrade must not create an account or session")

	// SSE over HTTP/3: open the event stream, deliver an offer, observe it,
	// then shut the QUIC server down while the stream is still open. The
	// shutdown hook must end the stream and awaitShutdown must return
	// promptly instead of waiting out the 30 s grace period.
	sid := shellPowerboxSessionFor(t, f.store, cookie).SessionID
	tx3 := beginTestTx(t, db)
	accountID, err := tx3.CredentialAccount(types.Credential{Type: "dev", ScopedID: "alice"})
	require.NoError(t, err)
	require.NoError(t, tx3.Commit())

	sseCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err = http.NewRequestWithContext(sseCtx, http.MethodGet, f.url("/shell/api/events"), nil)
	require.NoError(t, err)
	req.AddCookie(cookie)
	resp, err = f.client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "HTTP/3.0", resp.Proto)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	assert.Equal(t, "no-cache", resp.Header.Get("Cache-Control"))

	token := registerShellTestOffer(t, f.srv, accountID, sid,
		capnp.ErrorClient(assert.AnError), []bool{true},
		"a document", "can edit", "a shared document", []uint64{7})
	f.srv.powerbox.deliverOffer(context.Background(), token, powerboxBindings{
		accountID: accountID,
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
	var gotOffer shellPowerboxOfferDTO
	require.NoError(t, json.Unmarshal([]byte(dataLine), &gotOffer), "data: %s", dataLine)
	assert.Equal(t, token, gotOffer.Token)
	assert.Equal(t, "grain123", gotOffer.GrainID)

	streamDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, resp.Body)
		streamDone <- err
	}()

	sigs := make(chan os.Signal, 2)
	sigs <- syscall.SIGTERM
	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- awaitShutdown(testLogger(), sigs, []drainServer{f.h3}, &hijackTracker{})
	}()

	start := time.Now()
	select {
	case err := <-shutdownDone:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("awaitShutdown did not return promptly with an HTTP/3 SSE stream open")
	}
	assert.Less(t, time.Since(start), 3*time.Second,
		"shutdown must not wait out the 30 s grace period when closeEventStreams ends the SSE stream")

	select {
	case err := <-streamDone:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("the HTTP/3 SSE stream did not end during shutdown")
	}
}

// TestHTTP3CertRotationWithoutRestart proves that the certificate manager's
// TLS config serves a renewed certificate over HTTP/3 without restarting the
// HTTP/3 server: the same *http3Server serves certificate 1, Ensure installs
// certificate 2, and a fresh HTTP/3 client handshake observes the new leaf.
func TestHTTP3CertRotationWithoutRestart(t *testing.T) {
	base := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	var nowVal atomic.Value
	nowVal.Store(base)

	cert1PEM, key1PEM, err := certtls.GenerateSelfSigned([]string{"localhost"}, base)
	require.NoError(t, err)
	cert2PEM, key2PEM, err := certtls.GenerateSelfSigned([]string{"localhost"}, base.Add(70*24*time.Hour))
	require.NoError(t, err)
	leaf1, err := certtls.ParsePEMCertificate(cert1PEM)
	require.NoError(t, err)
	leaf2, err := certtls.ParsePEMCertificate(cert2PEM)
	require.NoError(t, err)
	require.NotEqual(t, 0, leaf1.SerialNumber.Cmp(leaf2.SerialNumber),
		"the two generated certificates must carry different serials")

	type certPair struct {
		cert, key []byte
	}
	var mu sync.Mutex
	current := certPair{cert: cert1PEM, key: key1PEM}
	obtains := 0

	mgr := certtls.NewManager(certtls.Options{
		StoreDir:     filepath.Join(t.TempDir(), "certs", "localhost"),
		Domains:      []string{"localhost"},
		AttemptsPath: filepath.Join(t.TempDir(), "acme", "attempts.json"),
		Now:          func() time.Time { return nowVal.Load().(time.Time) },
		Obtain: func(context.Context, []string) ([]byte, []byte, error) {
			mu.Lock()
			defer mu.Unlock()
			obtains++
			return current.cert, current.key, nil
		},
	})
	require.NoError(t, mgr.Ensure(context.Background()))
	mu.Lock()
	assert.Equal(t, 1, obtains)
	mu.Unlock()

	conn, err := bindUDPListener(context.Background(), listenerSpec{
		Network: "udp4", Addr: "127.0.0.1:0", TLS: true, UDP: true,
	})
	require.NoError(t, err)
	port := conn.LocalAddr().(*net.UDPAddr).Port
	h3 := newHTTP3Server(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), http3TLSConfig(mgr.TLSConfig()), conn)
	go func() { _ = serveHTTP3(context.Background(), testLogger(), h3) }()
	t.Cleanup(func() { _ = h3.Close() })

	// handshakeSerial performs one HTTP/3 request with a brand-new transport
	// (no TLS session cache, so no resumed session can hide a certificate
	// swap) and returns the leaf serial the client actually received.
	handshakeSerial := func(t *testing.T) *big.Int {
		t.Helper()
		var seenMu sync.Mutex
		var seen *big.Int
		tr := &http3.Transport{
			TLSClientConfig: &tls.Config{
				ServerName: "localhost",
				//nolint:gosec // test client connects to the test server's self-signed cert
				InsecureSkipVerify: true,
				VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
					cert, err := x509.ParseCertificate(rawCerts[0])
					if err != nil {
						return err
					}
					seenMu.Lock()
					seen = cert.SerialNumber
					seenMu.Unlock()
					return nil
				},
			},
		}
		t.Cleanup(func() { _ = tr.Close() })
		client := &http.Client{Transport: tr}
		resp, err := client.Get(fmt.Sprintf("https://localhost:%d/", port))
		require.NoError(t, err)
		_, err = io.Copy(io.Discard, resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		seenMu.Lock()
		defer seenMu.Unlock()
		require.NotNil(t, seen, "the client did not observe a server certificate")
		return seen
	}

	got1 := handshakeSerial(t)
	assert.Equal(t, 0, leaf1.SerialNumber.Cmp(got1),
		"first handshake should serve serial %s, got %s", leaf1.SerialNumber, got1)

	// Advance the clock past the renewal threshold and swap the obtainer's
	// answer. Ensure reads the manager's shared atomic pointer through
	// GetCertificate; the HTTP/3 server is not restarted.
	nowVal.Store(base.Add(70 * 24 * time.Hour))
	mu.Lock()
	current = certPair{cert: cert2PEM, key: key2PEM}
	mu.Unlock()
	require.NoError(t, mgr.Ensure(context.Background()))
	mu.Lock()
	assert.Equal(t, 2, obtains, "Ensure should have renewed once the old cert was inside the renewal window")
	mu.Unlock()

	got2 := handshakeSerial(t)
	assert.Equal(t, 0, leaf2.SerialNumber.Cmp(got2),
		"after rotation the handshake should serve serial %s, got %s", leaf2.SerialNumber, got2)
	assert.NotEqual(t, 0, got1.Cmp(got2), "certificate rotation must not keep serving the old leaf")
}
