package servermain

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// securityHeaders sets a consistent baseline of low-risk HTTP response headers
// on every response (M10-07). It wraps outside checkExternalHost so rejected
// hosts and 404s carry the same headers as served pages.
//
// The headers are a default: a handler that sets the same name later overrides
// it (publish.go sets Referrer-Policy: no-referrer for public sites, which
// must keep winning). No CSP is set here; existing per-surface policies remain
// the source of truth.
func (s *server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")

		// HSTS is only meaningful (and only sent) on HTTPS responses. The
		// max-age is one year with includeSubDomains: every subdomain is
		// served by this Tempest instance (grain views, public sites, API
		// token hosts), all of which use the same HTTPS listeners. preload is
		// deliberately not added; it is effectively irreversible and needs the
		// operator's decision.
		if s.cfg.HTTP.isHTTPS(req) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}

		// Alt-Svc advertises the HTTP/3 endpoint (M15-02). It is a default
		// like the headers above, so a handler that sets or deletes it later
		// wins. It is only meaningful on a direct TLS connection: behind a
		// TLS-terminating reverse proxy (TRUST_PROXY) the proxy owns HTTP/3
		// discovery and advertising Tempest's local UDP port would be wrong.
		if v := s.altSvcHeader(req); v != "" {
			h.Set("Alt-Svc", v)
		}

		// Only root-host pages are refused framing. Grain UIs live on
		// ui-<grainID>.<root> and are framed by the root shell, and public
		// sites carry their own frame-ancestors CSP; setting
		// X-Frame-Options globally would break every app.
		_, host := s.cfg.HTTP.externalRequest(req)
		if s.cfg.HTTP.RootDomain != "" && strings.EqualFold(host, s.cfg.HTTP.RootDomain) {
			h.Set("X-Frame-Options", "DENY")
		}

		next.ServeHTTP(w, req)
	})
}

// altSvcHeader returns the Alt-Svc value advertising the HTTP/3 listener, or
// "". It requires HTTP3_ENABLED and a direct TLS connection (req.TLS != nil),
// not isHTTPS(req): with TRUST_PROXY an X-Forwarded-Proto of https means a
// proxy terminated TLS and owns HTTP/3 discovery, and plain HTTP responses
// never carry Alt-Svc.
//
// A non-numeric or out-of-range HTTPS_PORT is omitted rather than emitted as
// an invalid value. No startup warning is logged for it here: when HTTPS is
// enabled at all, listenerSpecs/bindListener already fails to bind such a
// port before the server can serve a single request, so this branch is only a
// defensive guard (covered by TestAltSvcHeader).
func (s *server) altSvcHeader(req *http.Request) string {
	if !s.cfg.HTTP.HTTP3 || req.TLS == nil {
		return ""
	}
	port, err := strconv.Atoi(s.cfg.HTTP.TLSPort)
	if err != nil || port < 1 || port > 65535 {
		return ""
	}
	return fmt.Sprintf("h3=\":%d\"; ma=86400", port)
}
