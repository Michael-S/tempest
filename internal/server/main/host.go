package servermain

import (
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// uiSubdomainLabelPattern is the alphabet and length bound of one DNS label
// below the root domain. Grain view hosts are named "ui-<grainID>", and grain
// IDs are base64url (alphanumerics, '-' and '_'), so the label alphabet must
// include those or grains whose ids contain them cannot be routed. The bound of
// 64 keeps it inside one DNS label. Both the router's Host matcher and the
// label check below use this one string, so they cannot drift apart.
const uiSubdomainLabelPattern = `[A-Za-z0-9_-]{1,64}`

// uiSubdomainLabelRE matches the whole label of a grain view host, including
// the "ui-" prefix the shell adds. The router captures only the part after the
// prefix; this rejects a crafted label with 403 before any route is reached.
var uiSubdomainLabelRE = regexp.MustCompile(`^ui-` + uiSubdomainLabelPattern + `$`)

// checkExternalHost rejects requests whose effective Host is not one we serve,
// before any route (and so before any capability) is reached.
//
// It wraps the router rather than being registered with Router.Use: gorilla/mux
// only builds the middleware chain after a route matches, so a foreign Host
// (the DNS-rebinding case, where no route matches) would reach the
// NotFoundHandler without ever running the check.
//
// When TrustProxy is set the X-Forwarded-* headers are authoritative, so we
// also rewrite req.Host: the router's Host matchers need the client-facing
// name.  (We deliberately do not set req.URL.Scheme: gorilla/mux then treats
// the URL as absolute and matches Host against req.URL.Host instead.)
func (s *server) checkExternalHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, host := s.cfg.HTTP.externalRequest(req)
		if !validHost(host, s.cfg.HTTP.RootDomain) {
			s.log.Debug("Rejecting request with unexpected Host",
				"host", host,
				"remote-addr", req.RemoteAddr,
			)
			http.Error(w, "unexpected Host", http.StatusForbidden)
			return
		}
		if s.cfg.HTTP.TrustProxy {
			req.Host = host
		}
		next.ServeHTTP(w, req)
	})
}

// validHost reports whether host is the root domain or a single label below
// it. Both values may carry a port; they are compared as given so that this
// check and the router's Host matchers (which match the port too) agree.
func validHost(host, root string) bool {
	host = strings.ToLower(host)
	root = strings.ToLower(root)
	if host == root {
		return true
	}
	// An IP literal (with or without a port) can never have subdomains; a
	// BASE_URL using one is a deliberate special case (see config.go).
	hostname := root
	if h, _, err := net.SplitHostPort(root); err == nil {
		hostname = h
	}
	if net.ParseIP(strings.Trim(hostname, "[]")) != nil {
		return false
	}
	label, ok := strings.CutSuffix(host, "."+root)
	if !ok || label == "" || strings.Contains(label, ".") {
		return false
	}
	return true
}

// allowedCapnpOrigin reports whether a /_capnp-api request may proceed. A
// missing Origin is allowed: non-browser clients (curl, the CLI) send none and
// carry no ambient cookie, which is what an Origin check protects against.
func (c HTTPConfig) allowedCapnpOrigin(req *http.Request) bool {
	origin := req.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, c.RootDomain)
}

// isLocalRedirectPath reports whether p is a same-origin absolute path and
// therefore safe to use as a redirect target. It rejects scheme-relative
// ("//evil.example"), absolute URLs, and backslashes/line breaks, which
// browsers or proxies may interpret as authority separators.
func isLocalRedirectPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return false
	}
	if strings.ContainsAny(p, "\\\r\n") {
		return false
	}
	u, err := url.Parse(p)
	if err != nil {
		return false
	}
	return u.Scheme == "" && u.Host == ""
}
