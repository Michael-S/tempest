package servermain

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime/pprof"
	"sort"
	"strings"
	"sync"

	"zenhack.net/go/tempest/internal/common/capnplimit"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/resourcemon"
)

// interfaceCategory names one client-interface side that the server process
// serves (M9-06 R1). The string values are the Prometheus label values.
type interfaceCategory string

const (
	// interfaceShell is the root host minus the capnp websocket: the shell
	// assets and the root-host JSON/admin routes (they share this bucket).
	interfaceShell interfaceCategory = "shell"
	// interfaceCapnpAPI is the root host's /_capnp-api capnp websocket.
	interfaceCapnpAPI interfaceCategory = "capnp-api"
	// interfaceAppProxy is a ui-<grainID>.<root> grain app UI reverse proxy.
	interfaceAppProxy interfaceCategory = "app-proxy"
	// interfaceOther is everything else: public sites, API-token hosts and
	// requests with a host that is not ours. It is never keyed by host.
	interfaceOther interfaceCategory = "other"
)

// defaultInterfaceGrainCap bounds the per-grain app-proxy counter map. A new
// grain id beyond the cap is counted in the overflow bucket instead, so a
// hostile Host header family cannot grow the map or Prometheus cardinality.
const defaultInterfaceGrainCap = 1024

// interfaceCategories is the fixed output order of the four categories.
var interfaceCategories = []interfaceCategory{
	interfaceShell, interfaceCapnpAPI, interfaceAppProxy, interfaceOther,
}

// interfaceCounters is one counter set, guarded by interfaceMetrics.mu.
type interfaceCounters struct {
	requests      uint64
	active        int64
	requestBytes  uint64
	responseBytes uint64
}

// interfaceMetrics holds the bounded, server-side per-interface cost counters
// (M9-06). The zero value is ready to use: maps are created lazily under the
// mutex, so a minimal server value in a unit test never panics. It is a value
// field on server rather than a pointer for that reason.
type interfaceMetrics struct {
	mu       sync.Mutex
	grainCap int // 0 means defaultInterfaceGrainCap; tests set a small cap
	category map[interfaceCategory]*interfaceCounters
	grains   map[types.GrainID]*interfaceCounters
	overflow interfaceCounters // app-proxy requests for grains beyond the cap

	capnpOpen        int64
	capnpInMessages  uint64
	capnpOutMessages uint64
	capnpInBytes     uint64
	capnpOutBytes    uint64
}

func (m *interfaceMetrics) ensureLocked() {
	if m.category == nil {
		m.category = make(map[interfaceCategory]*interfaceCounters, len(interfaceCategories))
	}
	if m.grains == nil {
		m.grains = make(map[types.GrainID]*interfaceCounters)
	}
}

func (m *interfaceMetrics) capLocked() int {
	if m.grainCap > 0 {
		return m.grainCap
	}
	return defaultInterfaceGrainCap
}

func (m *interfaceMetrics) categoryLocked(cat interfaceCategory) *interfaceCounters {
	c := m.category[cat]
	if c == nil {
		c = &interfaceCounters{}
		m.category[cat] = c
	}
	return c
}

// grainLocked returns the counter set for grainID, creating an entry when
// create is true and the map is below its cap. Once an id is in the map it
// always updates in place; an id that did not fit at creation time uses the
// overflow bucket for both its begin and its end.
func (m *interfaceMetrics) grainLocked(grainID types.GrainID, create bool) *interfaceCounters {
	if g, ok := m.grains[grainID]; ok {
		return g
	}
	if !create || len(m.grains) >= m.capLocked() {
		return &m.overflow
	}
	g := &interfaceCounters{}
	m.grains[grainID] = g
	return g
}

func (m *interfaceMetrics) beginRequest(cat interfaceCategory, grainID types.GrainID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	c := m.categoryLocked(cat)
	c.requests++
	c.active++
	if cat == interfaceAppProxy && grainID != "" {
		g := m.grainLocked(grainID, true)
		g.requests++
		g.active++
	}
}

func (m *interfaceMetrics) endRequest(cat interfaceCategory, grainID types.GrainID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	c := m.categoryLocked(cat)
	if c.active > 0 {
		c.active--
	}
	if cat == interfaceAppProxy && grainID != "" {
		g := m.grainLocked(grainID, false)
		if g.active > 0 {
			g.active--
		}
	}
}

func (m *interfaceMetrics) addRequestBytes(cat interfaceCategory, grainID types.GrainID, n uint64) {
	if n == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	m.categoryLocked(cat).requestBytes += n
	if cat == interfaceAppProxy && grainID != "" {
		m.grainLocked(grainID, false).requestBytes += n
	}
}

func (m *interfaceMetrics) addResponseBytes(cat interfaceCategory, grainID types.GrainID, n uint64) {
	if n == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	m.categoryLocked(cat).responseBytes += n
	if cat == interfaceAppProxy && grainID != "" {
		m.grainLocked(grainID, false).responseBytes += n
	}
}

// capnpConnectionOpened records an open browser capnp websocket.
func (m *interfaceMetrics) capnpConnectionOpened() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.capnpOpen++
}

// capnpConnectionClosed records the end of a browser capnp websocket and adds
// the connection's cumulative codec stats to the global totals. Live frame
// counts are only added at close, so a long-lived connection's messages become
// visible when it ends while capnpOpen shows it is still connected.
func (m *interfaceMetrics) capnpConnectionClosed(stats capnplimit.CodecStats) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.capnpOpen > 0 {
		m.capnpOpen--
	}
	m.capnpInMessages += stats.InMessages
	m.capnpOutMessages += stats.OutMessages
	m.capnpInBytes += stats.InBytes
	m.capnpOutBytes += stats.OutBytes
}

// snapshot returns a copy of the counters for resourcemon.Snapshot. Per-grain
// entries are sorted by grain id; categories are always all four, in fixed
// order.
func (m *interfaceMetrics) snapshot() resourcemon.InterfaceStats {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out resourcemon.InterfaceStats
	out.Categories = make([]resourcemon.InterfaceCategoryStats, 0, len(interfaceCategories))
	for _, cat := range interfaceCategories {
		var c interfaceCounters
		if p := m.category[cat]; p != nil {
			c = *p
		}
		out.Categories = append(out.Categories, resourcemon.InterfaceCategoryStats{
			Interface:     string(cat),
			Requests:      c.requests,
			Active:        c.active,
			RequestBytes:  c.requestBytes,
			ResponseBytes: c.responseBytes,
		})
	}
	out.GrainProxyOverflow = resourcemon.InterfaceCounterStats{
		Requests:      m.overflow.requests,
		Active:        m.overflow.active,
		RequestBytes:  m.overflow.requestBytes,
		ResponseBytes: m.overflow.responseBytes,
	}
	out.Capnp = resourcemon.InterfaceCapnpStats{
		ConnectionsOpen: m.capnpOpen,
		InMessages:      m.capnpInMessages,
		OutMessages:     m.capnpOutMessages,
		InBytes:         m.capnpInBytes,
		OutBytes:        m.capnpOutBytes,
	}
	ids := make([]types.GrainID, 0, len(m.grains))
	for id := range m.grains {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out.Grains = make([]resourcemon.InterfaceGrainStats, 0, len(ids))
	for _, id := range ids {
		g := m.grains[id]
		out.Grains = append(out.Grains, resourcemon.InterfaceGrainStats{
			GrainID:       string(id),
			Requests:      g.requests,
			Active:        g.active,
			RequestBytes:  g.requestBytes,
			ResponseBytes: g.responseBytes,
		})
	}
	return out
}

// classifyInterface maps a request's host and path to an interface category
// and, for app-proxy requests, the grain id from its ui-<id> subdomain. Host
// comparison is case-insensitive and treats a port the same way validHost
// does: the root host and a subdomain label are compared against the
// configured root as given (which includes the port when BASE_URL has one).
// Anything that does not match the root host, a valid ui-<22-char base64url>
// label, or the capnp path is "other" with an empty grain id, so a hostile or
// malformed Host header is never used as a map key.
func classifyInterface(rootHost, host, path string) (interfaceCategory, types.GrainID) {
	root := strings.ToLower(rootHost)
	h := strings.ToLower(host)
	if h == root {
		if path == "/_capnp-api" {
			return interfaceCapnpAPI, ""
		}
		return interfaceShell, ""
	}
	label, ok := strings.CutSuffix(h, "."+root)
	if !ok || label == "" || strings.Contains(label, ".") {
		return interfaceOther, ""
	}
	if id, ok := strings.CutPrefix(label, "ui-"); ok && validInterfaceGrainID(id) {
		return interfaceAppProxy, types.GrainID(id)
	}
	return interfaceOther, ""
}

// validInterfaceGrainID reports whether id has the 22-character base64url
// shape of a grain id. The alphabet is checked explicitly because Go's base64
// decoder ignores embedded CR/LF and would accept a longer malformed label.
func validInterfaceGrainID(id string) bool {
	if len(id) != 22 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'A' && c <= 'Z':
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '-' || c == '_':
		default:
			return false
		}
	}
	return true
}

// interfacePprofLabels builds the pprof label set for a request handler. The
// grainID label is omitted for non-app-proxy requests. Labels are sampled and
// only label allocations made by the handler goroutine (goroutines it spawns
// inherit them, but work done elsewhere does not); do not add a pprof
// endpoint for them (option S3 was not selected).
func interfacePprofLabels(cat interfaceCategory, grainID types.GrainID) pprof.LabelSet {
	if grainID == "" {
		return pprof.Labels("component", string(cat))
	}
	return pprof.Labels("component", string(cat), "grainID", string(grainID))
}

// countingReadCloser counts request-body bytes as the handler (or the HTTP
// server) reads them. It never buffers.
type countingReadCloser struct {
	rc      io.ReadCloser
	m       *interfaceMetrics
	cat     interfaceCategory
	grainID types.GrainID
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	if n > 0 {
		c.m.addRequestBytes(c.cat, c.grainID, uint64(n))
	}
	return n, err
}

func (c *countingReadCloser) Close() error { return c.rc.Close() }

// interfaceResponseWriter counts response-body bytes written by the handler.
// It preserves http.Hijacker and http.Flusher (websocket upgrades and
// streaming) and exposes Unwrap for http.ResponseController. Bytes written
// after a hijack are websocket frames and are not counted here; the browser
// capnp codec counts its own frames via Stats(), and app-proxy websocket
// frames are not instrumented in this step.
type interfaceResponseWriter struct {
	http.ResponseWriter
	m       *interfaceMetrics
	cat     interfaceCategory
	grainID types.GrainID
}

func (w *interfaceResponseWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 {
		w.m.addResponseBytes(w.cat, w.grainID, uint64(n))
	}
	return n, err
}

func (w *interfaceResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *interfaceResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *interfaceResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijacking not supported")
	}
	return h.Hijack()
}

// observeInterfaces is the outermost middleware: it classifies every request
// (including requests checkExternalHost later rejects; they are counted as
// "other"), tracks requests/active/request bytes/response bytes per category
// and per grain, and runs the handler under pprof labels.
func (s *server) observeInterfaces(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, host := s.cfg.HTTP.externalRequest(req)
		cat, grainID := classifyInterface(s.cfg.HTTP.RootDomain, host, req.URL.Path)

		m := &s.interfaceMetrics
		m.beginRequest(cat, grainID)
		defer m.endRequest(cat, grainID)

		if req.Body != nil {
			req.Body = &countingReadCloser{
				rc:      req.Body,
				m:       m,
				cat:     cat,
				grainID: grainID,
			}
		}
		rw := &interfaceResponseWriter{
			ResponseWriter: w,
			m:              m,
			cat:            cat,
			grainID:        grainID,
		}
		pprof.Do(req.Context(), interfacePprofLabels(cat, grainID), func(ctx context.Context) {
			next.ServeHTTP(rw, req.WithContext(ctx))
		})
	})
}
