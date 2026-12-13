package powerbox

import "strings"

// GrainOrigin returns the origin a grain's iframe is served from:
// `https://ui-<subdomain>.<root>`. The shell must check an incoming
// postMessage against exactly this value and post its reply to exactly this
// value; never "*", because the reply carries a bearer token.
func GrainOrigin(root string, tls bool, subdomain string) string {
	scheme := "http"
	if tls {
		scheme = "https"
	}
	return scheme + "://ui-" + subdomain + "." + root
}

// OriginSubdomain is the inverse of GrainOrigin: given an event.origin and the
// shell's own root host, it returns the grain subdomain the origin belongs to,
// or false when the origin is not one of this server's grain iframes (another
// host, the wrong scheme, a bare root URL, or a lookalike such as
// `https://evil.example.com`).
//
// This is the only trustworthy field of a message event: the app iframe and
// the shell are different origins, and event.data is whatever the sender
// chose to send.
func OriginSubdomain(origin, root string, tls bool) (string, bool) {
	scheme := "http://"
	if tls {
		scheme = "https://"
	}
	const prefix = "ui-"
	if !strings.HasPrefix(origin, scheme+prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(origin, scheme+prefix)
	suffix := "." + root
	if !strings.HasSuffix(rest, suffix) {
		return "", false
	}
	subdomain := strings.TrimSuffix(rest, suffix)
	if subdomain == "" || strings.ContainsAny(subdomain, "/?#") {
		return "", false
	}
	return subdomain, true
}
