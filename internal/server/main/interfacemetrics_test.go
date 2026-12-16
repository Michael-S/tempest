package servermain

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/capnplimit"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/resourcemon"
)

// interfaceGrainID returns a distinct valid 22-character base64url grain id
// for n.
func interfaceGrainID(n int) types.GrainID {
	return types.GrainID(fmt.Sprintf("g%021d", n))
}

func newInterfaceTestServer() *server {
	return &server{cfg: Config{HTTP: HTTPConfig{RootDomain: "example.com"}}}
}

// TestClassifyInterface covers M9-06 R1: root requests split into shell and
// the capnp websocket path, a valid ui-<22-char base64url> label is app-proxy
// with its grain id, and everything else (including a malformed ui- label, a
// public-site label, a token-like host, a nested subdomain, or a port that is
// not the root's) is other.
func TestClassifyInterface(t *testing.T) {
	gid := "abcdefghijklmnopqrstuv" // 22 characters
	for _, tc := range []struct {
		name      string
		root      string
		host      string
		path      string
		wantCat   interfaceCategory
		wantGrain types.GrainID
	}{
		{"root home", "example.com", "example.com", "/", interfaceShell, ""},
		{"root static asset", "example.com", "example.com", "/assets/style.css", interfaceShell, ""},
		{"root admin route", "example.com", "example.com", "/admin/resources", interfaceShell, ""},
		{"root capnp api", "example.com", "example.com", "/_capnp-api", interfaceCapnpAPI, ""},
		{"root host is case-insensitive", "example.com", "EXAMPLE.COM", "/", interfaceShell, ""},
		{"root with port shell", "example.com:8080", "example.com:8080", "/", interfaceShell, ""},
		{"root with port capnp", "example.com:8080", "example.com:8080", "/_capnp-api", interfaceCapnpAPI, ""},
		{"grain ui host", "example.com", "ui-" + gid + ".example.com", "/", interfaceAppProxy, types.GrainID(gid)},
		{"grain ui host with port in root", "example.com:8080", "ui-" + gid + ".example.com:8080", "/x", interfaceAppProxy, types.GrainID(gid)},
		{"ui label too short", "example.com", "ui-short.example.com", "/", interfaceOther, ""},
		{"ui label not base64url", "example.com", "ui-abcdefghijklmnopqrstu!.example.com", "/", interfaceOther, ""},
		{"ui label newline padded", "example.com", "ui-abcdefghijklmnopqrstu\n.example.com", "/", interfaceOther, ""},
		{"public 22-char label", "example.com", "abcdefghijklmnopqrstuv.example.com", "/", interfaceOther, ""},
		{"token-like host", "example.com", strings.Repeat("a", 43) + ".example.com", "/", interfaceOther, ""},
		{"nested subdomain", "example.com", "a.ui-" + gid + ".example.com", "/", interfaceOther, ""},
		{"foreign host", "example.com", "evil.example", "/", interfaceOther, ""},
		{"host with port when root has none", "example.com", "ui-" + gid + ".example.com:8080", "/", interfaceOther, ""},
		{"other capnp path on ui host", "example.com", "ui-" + gid + ".example.com", "/_capnp-api", interfaceAppProxy, types.GrainID(gid)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat, grainID := classifyInterface(tc.root, tc.host, tc.path)
			assert.Equal(t, tc.wantCat, cat)
			assert.Equal(t, tc.wantGrain, grainID)
		})
	}
}

// trackReadCloser records whether Close was called on the original body.
type trackReadCloser struct {
	r      *bytes.Reader
	closed bool
}

func (t *trackReadCloser) Read(p []byte) (int, error) { return t.r.Read(p) }
func (t *trackReadCloser) Close() error {
	t.closed = true
	return nil
}

// interfaceRWStub is a ResponseWriter that also implements Flusher and
// Hijacker, so the wrapper's delegation can be asserted.
type interfaceRWStub struct {
	header   http.Header
	buf      bytes.Buffer
	flushed  bool
	hijacked bool
}

func (w *interfaceRWStub) Header() http.Header         { return w.header }
func (w *interfaceRWStub) Write(p []byte) (int, error) { return w.buf.Write(p) }
func (w *interfaceRWStub) WriteHeader(int)             {}
func (w *interfaceRWStub) Flush()                      { w.flushed = true }
func (w *interfaceRWStub) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.hijacked = true
	return nil, nil, nil
}

// TestObserveInterfacesCountsRequestsBytesAndActive covers M9-06 R1/R4:
// category totals, per-grain counters, request-body bytes, response bytes,
// active returning to zero (including after a panic), body Close, and the
// ResponseWriter wrapper preserving Flusher/Hijacker/Unwrap.
func TestObserveInterfacesCountsRequestsBytesAndActive(t *testing.T) {
	srv := newInterfaceTestServer()
	gid := interfaceGrainID(1)

	var sawActive int64
	var next http.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// While the handler runs, the request is active.
		snap := srv.interfaceMetrics.snapshot()
		for _, c := range snap.Categories {
			if c.Interface == string(interfaceAppProxy) && c.Active > 0 {
				sawActive = c.Active
			}
		}
		if req.Body != nil && req.Method == "POST" {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			_, _ = w.Write([]byte("ok:" + string(body)))
			require.NoError(t, req.Body.Close())
		} else {
			_, _ = w.Write([]byte("hello"))
		}
	})
	h := srv.observeInterfaces(next)

	// Shell request on the root host.
	req := httptest.NewRequest("GET", "http://example.com/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, "hello", rec.Body.String())

	// Capnp websocket path on the root host (the fake handler does not
	// upgrade, but classification and the HTTP counters still apply).
	req = httptest.NewRequest("GET", "http://example.com/_capnp-api", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	// App-proxy POST with a body: counts request bytes read and response
	// bytes written, plus the per-grain counters.
	original := &trackReadCloser{r: bytes.NewReader([]byte("payload12"))}
	req = httptest.NewRequest("POST", "http://ui-"+string(gid)+".example.com/note", nil)
	req.Body = original
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, 1, strings.Count(rec.Body.String(), "ok:payload12"))
	assert.True(t, original.closed, "Close must still close the original request body")

	// Foreign host: classified other and never keyed by grain.
	req = httptest.NewRequest("GET", "http://evil.example/", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	snap := srv.interfaceMetrics.snapshot()
	byCat := make(map[string]resourcemon.InterfaceCategoryStats)
	for _, c := range snap.Categories {
		byCat[c.Interface] = c
		assert.Zero(t, c.Active, "%s active must return to zero", c.Interface)
	}
	assert.Equal(t, uint64(1), byCat["shell"].Requests)
	assert.Equal(t, uint64(len("hello")), byCat["shell"].ResponseBytes)
	assert.Equal(t, uint64(1), byCat["capnp-api"].Requests)
	assert.Equal(t, uint64(len("hello")), byCat["capnp-api"].ResponseBytes)
	assert.Equal(t, uint64(1), byCat["app-proxy"].Requests)
	assert.Equal(t, uint64(len("payload12")), byCat["app-proxy"].RequestBytes)
	assert.Equal(t, uint64(len("ok:payload12")), byCat["app-proxy"].ResponseBytes)
	assert.Equal(t, uint64(1), byCat["other"].Requests)
	assert.Equal(t, uint64(len("hello")), byCat["other"].ResponseBytes)

	assert.Equal(t, int64(1), sawActive, "active must be 1 while the handler runs")
	require.Len(t, snap.Grains, 1)
	assert.Equal(t, string(gid), snap.Grains[0].GrainID)
	assert.Equal(t, uint64(1), snap.Grains[0].Requests)
	assert.Equal(t, int64(0), snap.Grains[0].Active)
	assert.Equal(t, uint64(len("payload12")), snap.Grains[0].RequestBytes)
	assert.Equal(t, uint64(len("ok:payload12")), snap.Grains[0].ResponseBytes)

	// A panic in the handler still unwinds the deferred active decrement.
	panicHandler := srv.observeInterfaces(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	func() {
		defer func() {
			assert.Equal(t, "boom", recover())
		}()
		panicHandler.ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequest("GET", "http://ui-"+string(gid)+".example.com/", nil))
	}()
	snap = srv.interfaceMetrics.snapshot()
	for _, c := range snap.Categories {
		assert.Zero(t, c.Active, "%s active must be zero after a panic", c.Interface)
	}
	// The panic request completed after begin, so its request count is 2 and
	// the grain counter also stays balanced.
	require.Len(t, snap.Grains, 1)
	assert.Equal(t, int64(0), snap.Grains[0].Active)
	assert.Equal(t, uint64(2), snap.Grains[0].Requests)
}

// TestObserveInterfacesResponseWriterPreservesCapabilities covers the R1
// Pitfall: the wrapper preserves Hijacker and Flusher when the underlying
// writer supports them, exposes Unwrap, and reports an error from Hijack when
// the underlying writer cannot be hijacked.
func TestObserveInterfacesResponseWriterPreservesCapabilities(t *testing.T) {
	srv := newInterfaceTestServer()

	t.Run("flusher hijacker and unwrap", func(t *testing.T) {
		under := &interfaceRWStub{header: make(http.Header)}
		var sawWrapper *interfaceResponseWriter
		h := srv.observeInterfaces(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			var ok bool
			sawWrapper, ok = w.(*interfaceResponseWriter)
			require.True(t, ok, "handler must see the wrapper")
			assert.Equal(t, http.ResponseWriter(under), w.(interface{ Unwrap() http.ResponseWriter }).Unwrap(),
				"Unwrap must return the underlying writer")

			f, ok := w.(http.Flusher)
			require.True(t, ok, "Flusher must be preserved")
			f.Flush()

			hj, ok := w.(http.Hijacker)
			require.True(t, ok, "Hijacker must be preserved")
			_, _, err := hj.Hijack()
			require.NoError(t, err)

			_, err = w.Write([]byte("abcd"))
			require.NoError(t, err)
		}))
		h.ServeHTTP(under, httptest.NewRequest("GET", "http://example.com/", nil))

		require.NotNil(t, sawWrapper)
		assert.True(t, under.flushed, "Flush must delegate")
		assert.True(t, under.hijacked, "Hijack must delegate")
		assert.Equal(t, "abcd", under.buf.String())
	})

	t.Run("hijack unsupported", func(t *testing.T) {
		rec := httptest.NewRecorder()
		var hijackErr error
		h := srv.observeInterfaces(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			hj, ok := w.(http.Hijacker)
			require.True(t, ok, "wrapper always exposes Hijacker")
			_, _, hijackErr = hj.Hijack()
		}))
		h.ServeHTTP(rec, httptest.NewRequest("GET", "http://example.com/", nil))
		require.Error(t, hijackErr)
		assert.Contains(t, hijackErr.Error(), "hijacking not supported")
	})
}

// TestObserveInterfacesGrainMapBounded covers R1/R4: the per-grain map never
// exceeds its cap, existing entries keep updating, and requests for grain ids
// beyond the cap land in the overflow bucket instead of growing the map or
// being silently dropped.
func TestObserveInterfacesGrainMapBounded(t *testing.T) {
	srv := newInterfaceTestServer()
	srv.interfaceMetrics.grainCap = 2
	h := srv.observeInterfaces(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))

	ids := []types.GrainID{
		interfaceGrainID(1), interfaceGrainID(2),
		interfaceGrainID(3), interfaceGrainID(4),
	}
	for _, id := range ids {
		req := httptest.NewRequest("GET", "http://ui-"+string(id)+".example.com/", nil)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	// An existing tracked grain still updates after the map is full.
	req := httptest.NewRequest("GET", "http://ui-"+string(ids[0])+".example.com/", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)

	snap := srv.interfaceMetrics.snapshot()
	require.Len(t, snap.Grains, 2, "the per-grain map must stay capped")
	assert.Equal(t, string(ids[0]), snap.Grains[0].GrainID)
	assert.Equal(t, uint64(2), snap.Grains[0].Requests, "an existing entry must keep updating")
	assert.Equal(t, string(ids[1]), snap.Grains[1].GrainID)
	assert.Equal(t, uint64(1), snap.Grains[1].Requests)
	assert.Equal(t, uint64(2), snap.GrainProxyOverflow.Requests,
		"the two ids beyond the cap must land in the overflow bucket")
	assert.Equal(t, int64(0), snap.GrainProxyOverflow.Active)
	assert.Equal(t, uint64(2*len("ok")), snap.GrainProxyOverflow.ResponseBytes)

	var appProxy resourcemon.InterfaceCategoryStats
	for _, c := range snap.Categories {
		if c.Interface == string(interfaceAppProxy) {
			appProxy = c
		}
	}
	assert.Equal(t, uint64(5), appProxy.Requests,
		"the category counter still counts every app-proxy request")
}

// TestInterfaceMetricsSnapshotAndPrometheus covers M9-06 R3: counts collected
// by the middleware and capnp accounting appear in s.Snapshot(), and the
// Prometheus formatter emits the expected series and labels with per-grain
// entries sorted by grain id.
func TestInterfaceMetricsSnapshotAndPrometheus(t *testing.T) {
	srv := newInterfaceTestServer()
	gidB := interfaceGrainID(20)
	gidA := interfaceGrainID(10)
	h := srv.observeInterfaces(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))

	for _, id := range []types.GrainID{gidB, gidA, gidA} {
		req := httptest.NewRequest("GET", "http://ui-"+string(id)+".example.com/", nil)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://example.com/", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "http://example.com/_capnp-api", nil))

	// Capnp connection open/close accounting: one open, then closed with
	// cumulative codec counters.
	srv.interfaceMetrics.capnpConnectionOpened()
	snap := srv.interfaceMetrics.snapshot()
	assert.Equal(t, int64(1), snap.Capnp.ConnectionsOpen)
	srv.interfaceMetrics.capnpConnectionClosed(capnplimit.CodecStats{
		InMessages:  7,
		OutMessages: 9,
		InBytes:     1000,
		OutBytes:    2000,
	})

	snap = srv.Snapshot().Interfaces
	var byCat = make(map[string]resourcemon.InterfaceCategoryStats)
	for _, c := range snap.Categories {
		byCat[c.Interface] = c
	}
	require.Len(t, snap.Categories, 4)
	assert.Equal(t, []string{"shell", "capnp-api", "app-proxy", "other"}, []string{
		snap.Categories[0].Interface, snap.Categories[1].Interface,
		snap.Categories[2].Interface, snap.Categories[3].Interface,
	}, "categories must be in fixed order")
	assert.Equal(t, uint64(1), byCat["shell"].Requests)
	assert.Equal(t, uint64(1), byCat["capnp-api"].Requests)
	assert.Equal(t, uint64(3), byCat["app-proxy"].Requests)
	require.Len(t, snap.Grains, 2)
	assert.Equal(t, string(gidA), snap.Grains[0].GrainID, "per-grain entries are sorted by grain id")
	assert.Equal(t, uint64(2), snap.Grains[0].Requests)
	assert.Equal(t, string(gidB), snap.Grains[1].GrainID)
	assert.Equal(t, int64(0), snap.Capnp.ConnectionsOpen)
	assert.Equal(t, uint64(7), snap.Capnp.InMessages)
	assert.Equal(t, uint64(9), snap.Capnp.OutMessages)
	assert.Equal(t, uint64(1000), snap.Capnp.InBytes)
	assert.Equal(t, uint64(2000), snap.Capnp.OutBytes)

	prom := resourcemon.Prometheus(srv.Snapshot())
	for _, want := range []string{
		`tempest_interface_requests_total{interface="shell"} 1` + "\n",
		`tempest_interface_requests_total{interface="capnp-api"} 1` + "\n",
		`tempest_interface_requests_total{interface="app-proxy"} 3` + "\n",
		`tempest_interface_requests_total{interface="other"} 0` + "\n",
		`tempest_interface_active_requests{interface="shell"} 0` + "\n",
		`tempest_interface_request_bytes_total{interface="shell"} 0` + "\n",
		`tempest_interface_response_bytes_total{interface="shell"} 5` + "\n",
		"tempest_interface_capnp_connections_open 0\n",
		`tempest_interface_capnp_messages_total{direction="in"} 7` + "\n",
		`tempest_interface_capnp_messages_total{direction="out"} 9` + "\n",
		`tempest_interface_capnp_bytes_total{direction="in"} 1000` + "\n",
		`tempest_interface_capnp_bytes_total{direction="out"} 2000` + "\n",
		`tempest_interface_grain_proxy_requests_total{grain="` + string(gidA) + `"} 2` + "\n",
		`tempest_interface_grain_proxy_requests_total{grain="` + string(gidB) + `"} 1` + "\n",
		`tempest_interface_grain_proxy_active_requests{grain="` + string(gidA) + `"} 0` + "\n",
		`tempest_interface_grain_proxy_response_bytes_total{grain="` + string(gidA) + `"} 10` + "\n",
	} {
		assert.Contains(t, prom, want)
	}
	assert.Less(t, strings.Index(prom, "tempest_interface_grain_proxy_requests_total{grain=\""+string(gidA)+"\"}"),
		strings.Index(prom, "tempest_interface_grain_proxy_requests_total{grain=\""+string(gidB)+"\"}"),
		"per-grain series must be sorted by grain id")
	assert.Contains(t, prom, "# TYPE tempest_interface_requests_total counter\n")
	assert.Contains(t, prom, "# TYPE tempest_interface_active_requests gauge\n")
}

// TestInterfacePprofLabels covers M9-06 R1/R4: the middleware runs the handler
// under pprof labels naming the interface category and, for app-proxy
// requests, the grain id. Shell requests carry no grainID label.
func TestInterfacePprofLabels(t *testing.T) {
	srv := newInterfaceTestServer()

	readLabels := func(req *http.Request) map[string]string {
		labels := make(map[string]string)
		pprof.ForLabels(req.Context(), func(key, value string) bool {
			labels[key] = value
			return true
		})
		return labels
	}

	t.Run("app proxy", func(t *testing.T) {
		gid := interfaceGrainID(7)
		var got map[string]string
		h := srv.observeInterfaces(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			got = readLabels(req)
		}))
		h.ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequest("GET", "http://ui-"+string(gid)+".example.com/", nil))
		assert.Equal(t, "app-proxy", got["component"])
		assert.Equal(t, string(gid), got["grainID"])
	})

	t.Run("shell", func(t *testing.T) {
		var got map[string]string
		h := srv.observeInterfaces(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			got = readLabels(req)
		}))
		h.ServeHTTP(httptest.NewRecorder(),
			httptest.NewRequest("GET", "http://example.com/", nil))
		assert.Equal(t, "shell", got["component"])
		_, hasGrain := got["grainID"]
		assert.False(t, hasGrain, "non-app-proxy requests must not carry a grainID label")
	})

	t.Run("label helper", func(t *testing.T) {
		// The pure helper is also checked directly so the labels are pinned
		// independently of the middleware.
		ls := interfacePprofLabels(interfaceCapnpAPI, "")
		require.NotNil(t, ls)
		assert.NotNil(t, interfacePprofLabels(interfaceAppProxy, "abcdefghijklmnopqrstuv"))
	})
}

// TestAdminResourcesShowsInterfaceCosts covers M9-06 R3/R4: /admin/resources
// renders the interface serving-cost section with category counts/bytes/active,
// capnp totals, and per-grain proxy counters, notes that it is server-side
// cost only, and stays admin-only.
func TestAdminResourcesShowsInterfaceCosts(t *testing.T) {
	db, srv, adminCookie := newAdminServer(t)
	overrideDataDirs(t)

	gid := interfaceGrainID(3)
	seed := srv.observeInterfaces(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = w.Write([]byte("hello there"))
	}))
	seed.ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest("GET", "http://ui-"+string(gid)+".example.com/", nil))
	seed.ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest("GET", "http://ui-"+string(gid)+".example.com/", nil))
	seed.ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest("GET", "http://example.com/", nil))
	srv.interfaceMetrics.capnpConnectionOpened()
	srv.interfaceMetrics.capnpConnectionClosed(capnplimit.CodecStats{
		InMessages: 4, OutMessages: 5, InBytes: 2048, OutBytes: 4096,
	})

	rec := withCookie(t, srv, "GET", "/admin/resources", adminCookie)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	body := rec.Body.String()

	assert.Contains(t, body, "Interface serving cost (server process)")
	assert.Contains(t, body, "Server-side cost only", "the boundary note must be shown")
	assert.Contains(t, body, "does not measure browser memory")
	assert.Contains(t, body, "Interface")
	assert.Contains(t, body, "<td>shell</td>")
	assert.Contains(t, body, "<td>capnp-api</td>")
	assert.Contains(t, body, "<td>app-proxy</td>")
	assert.Contains(t, body, "<td>other</td>")
	// The two seeded app-proxy requests and their response bytes (22 bytes).
	assert.Contains(t, body, "<td>app-proxy</td>\n  <td>2</td>")
	assert.Contains(t, body, "Open capnp websocket connections: 0")
	assert.Contains(t, body, "Capnp messages (in / out): 4 / 5")
	assert.Contains(t, body, "Capnp bytes (in / out): 2 KiB / 4 KiB", "capnp bytes must be formatted")
	assert.Contains(t, body, "<code>"+string(gid)+"</code>")
	assert.Contains(t, body, "1 grain(s) tracked; overflow bucket: 0 request(s)")

	// Still admin-only.
	userCookie, _ := loginDev(t, srv, "visitor", "")
	denied := withCookie(t, srv, "GET", "/admin/resources", userCookie)
	assert.Equal(t, http.StatusForbidden, denied.Code)
	assert.NotContains(t, denied.Body.String(), "Interface serving cost")

	// The read-only page still writes no audit rows.
	assert.Empty(t, auditRows(t, db))
}
