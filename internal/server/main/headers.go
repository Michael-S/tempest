package servermain

import (
	"net/http"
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
