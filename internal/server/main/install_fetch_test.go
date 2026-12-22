package servermain

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testSettingsSource adapts the map-backed fakeSource to settingsSource so a
// server fixture can swap in a mutable settings map.
type testSettingsSource struct{ fakeSource }

func (testSettingsSource) DisplayString(name string) string { return "" }
func (testSettingsSource) Origin(name string) string        { return "" }

// TestServerInstallURLPolicyUsesOwnSetting checks the server's install policy
// reads INSTALL_URL_ALLOW_PRIVATE_NETWORK from the server's live settings and
// not ALLOW_PRIVATE_NETWORK, and that the cached transport is per-server.
func TestServerInstallURLPolicyUsesOwnSetting(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	src := testSettingsSource{fakeSource{"ALLOW_PRIVATE_NETWORK": "true"}}
	srv.settings = src

	policy := srv.installURLPolicy()
	if policy.privateSetting != installURLAllowPrivateSetting {
		t.Fatalf("install policy privateSetting = %q, want %q", policy.privateSetting, installURLAllowPrivateSetting)
	}
	if err := policy.Check("10.0.0.1"); !errors.Is(err, errAddressDenied) {
		t.Errorf("Check(10.0.0.1) with only ALLOW_PRIVATE_NETWORK on = %v, want errAddressDenied", err)
	}

	src.fakeSource[installURLAllowPrivateSetting] = "true"
	if err := srv.installURLPolicy().Check("10.0.0.1"); err != nil {
		t.Errorf("Check(10.0.0.1) after enabling the install opt-in = %v, want nil", err)
	}

	tr1 := srv.defaultInstallURLTransport()
	tr2 := srv.defaultInstallURLTransport()
	if tr1 != tr2 {
		t.Error("defaultInstallURLTransport rebuilt the transport instead of caching it")
	}
	other, _ := newTestServer(t, db)
	if other.defaultInstallURLTransport() == tr1 {
		t.Error("two servers share one install-by-URL transport")
	}
}

// TestInstallURLFetchRejectsLoopback proves the production default (no test
// transport injected) no longer falls back to http.DefaultTransport: a
// loopback URL is refused before any TCP connection reaches the test server.
func TestInstallURLFetchRejectsLoopback(t *testing.T) {
	old := installURLTransport
	installURLTransport = nil
	t.Cleanup(func() { installURLTransport = old })

	var hits atomic.Int64
	pkgSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	t.Cleanup(pkgSrv.Close)

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)

	path, cleanup, err := srv.fetchInstallPackage(context.Background(), pkgSrv.URL+"/app.spk")
	require.Error(t, err)
	assert.Empty(t, path)
	assert.Nil(t, cleanup)
	assert.Contains(t, err.Error(), "address is not permitted by the network policy")
	assert.Equal(t, int64(0), hits.Load(), "the test server must never see a request")
}

// TestInstallURLTransportRejectsDeniedAddress checks the policy refusal on the
// transport's dial path for loopback (v4 and v4-mapped), link-local metadata
// and a private address, with no dialer connection attempted.
func TestInstallURLTransportRejectsDeniedAddress(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"127.0.0.1", "::ffff:127.0.0.1", "169.254.169.254", "10.0.0.1"} {
		answer := answer
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			r := &fakeResolver{answers: map[string][]string{"evil.example": {answer}}}
			d := &recordingDialer{conn: newPipeConn(t)}
			pd := &policyDialer{policy: testPolicy(fakeSource{}, r), timeout: time.Second, dialer: d}
			tr := installURLTransportFor(pd)
			defer tr.CloseIdleConnections()

			_, err := tr.DialContext(context.Background(), "tcp", "evil.example:443")
			require.Error(t, err)
			assert.True(t, errors.Is(err, errAddressDenied), "error = %v, want errAddressDenied", err)
			assert.Empty(t, d.addrs, "no connection may be attempted")
		})
	}
}

// TestInstallURLTransportUsesCheckedAddress mirrors ipnet_test.go's
// TestDialUsesCheckedAddress: the dialer sees the checked IP literal, not the
// hostname, and a rebinding second DNS answer is never consulted.
func TestInstallURLTransportUsesCheckedAddress(t *testing.T) {
	t.Parallel()
	r := &fakeResolver{answersFn: func(call int) []string {
		if call == 1 {
			return []string{"93.184.216.34"}
		}
		return []string{"127.0.0.1"}
	}}
	d := &recordingDialer{conn: newPipeConn(t)}
	pd := &policyDialer{policy: testPolicy(fakeSource{}, r), timeout: time.Second, dialer: d}
	tr := installURLTransportFor(pd)
	defer tr.CloseIdleConnections()

	conn, err := tr.DialContext(context.Background(), "tcp", "pkg.example:443")
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	assert.Equal(t, 1, r.calls, "the hostname must be resolved only once")
	assert.Equal(t, []string{"tcp 93.184.216.34:443"}, d.addrs,
		"the dialer must connect to the checked IP literal")
}

// TestInstallURLRejectsRedirectToPrivateHost checks the redirect policy refuses
// a hostname that resolves to loopback and a non-HTTPS redirect, while an
// allowed public host passes.
func TestInstallURLRejectsRedirectToPrivateHost(t *testing.T) {
	t.Parallel()
	p := testPolicy(fakeSource{}, &fakeResolver{answers: map[string][]string{
		"evil.example":   {"127.0.0.1"},
		"public.example": {"93.184.216.34"},
	}})
	check := installRedirectCheck(&p)
	via := []*http.Request{mustNewRequest(t, "https://public.example/app.spk")}

	req := mustNewRequest(t, "https://evil.example/app.spk")
	err := check(req, via)
	require.Error(t, err)
	assert.True(t, errors.Is(err, errAddressDenied), "error = %v, want errAddressDenied", err)
	assert.Contains(t, err.Error(), "refused address")

	if err := check(mustNewRequest(t, "https://public.example/app.spk"), via); err != nil {
		t.Errorf("redirect to a public host = %v, want nil", err)
	}
	if err := check(mustNewRequest(t, "http://public.example/app.spk"), via); err == nil {
		t.Error("redirect to http = nil, want a refusal")
	}
	if err := check(mustNewRequest(t, "https://public.example/app.spk"), append(via, via[0], via[0], via[0])); !errors.Is(err, errTooManyInstallRedirects) {
		t.Errorf("redirect over the limit = %v, want errTooManyInstallRedirects", err)
	}
}

func mustNewRequest(t *testing.T, rawURL string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}
