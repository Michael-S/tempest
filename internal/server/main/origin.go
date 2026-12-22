package servermain

import (
	"net/http"
	"strings"
)

// rootOriginGate rejects cross-site mutations on the root host (M13-01).
//
// The user-session cookie is SameSite=Strict, but SameSite is site-scoped: a
// grain app at ui-<grainID>.<root> or a published site at <publicId>.<root>
// is same-site with the root host, so a browser sends the root cookie on a
// request those origins initiate. This gate runs on every unsafe request to
// the root host and requires the Origin (or, when Origin is absent, Referer)
// header to name the root host. Requests with neither header are allowed so
// non-browser clients keep working. Read methods, grain hosts and public
// hosts pass through untouched.
func (s *server) rootOriginGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, req)
			return
		}
		_, host := s.cfg.HTTP.externalRequest(req)
		if !strings.EqualFold(host, s.cfg.HTTP.RootDomain) {
			next.ServeHTTP(w, req)
			return
		}
		if !s.cfg.HTTP.originMatchesRoot(req) {
			s.log.Debug("rejecting cross-site request",
				"method", req.Method,
				"path", req.URL.Path,
				"origin", req.Header.Get("Origin"),
				"referer", req.Header.Get("Referer"),
			)
			http.Error(w, "cross-site request rejected", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, req)
	})
}
