package servermain

import (
	"html/template"
	"net/http"
	"strings"
	"time"

	"zenhack.net/go/tempest/internal/browser/intl"
)

// langCookieName stores the shell's explicit ?lang=xx override (M7-03a R5).
const langCookieName = "lang"

// requestLocale resolves the locale for an HTTP request: the lang cookie
// override when it names a shipped catalog, else the best Accept-Language
// match, else English.
func requestLocale(req *http.Request) string {
	if c, err := req.Cookie(langCookieName); err == nil && intl.Supported(c.Value) {
		return intl.Negotiate(c.Value)
	}
	return intl.Negotiate(req.Header.Get("Accept-Language"))
}

// requestL10N returns the catalog-bound localization for req.
func requestL10N(req *http.Request) intl.L10N {
	return intl.ForLocale(requestLocale(req))
}

func (s *server) requestL10N(req *http.Request) intl.L10N {
	return requestL10N(req)
}

// templateFuncMap exposes the T template function (key plus args) to html/template. Parse-time
// callers pass the English catalog so the function name exists, then each
// render clones the template and replaces the closure with the request's
// catalog.
func templateFuncMap(l intl.L10N) template.FuncMap {
	return template.FuncMap{
		"T": func(key string, args ...any) string {
			return l.T(key, args...)
		},
	}
}

// roleLabel renders an account role identifier using the catalog.
func roleLabel(l intl.L10N, role string) string {
	switch role {
	case "visitor":
		return l.T("admin.role.visitor")
	case "user":
		return l.T("admin.role.user")
	case "admin":
		return l.T("admin.role.admin")
	}
	return role
}

// inviteStatusLabel renders an invite status for the admin list page.
func inviteStatusLabel(l intl.L10N, status string) string {
	switch status {
	case "live":
		return l.T("invites.status_live")
	case "used":
		return l.T("invites.status_used")
	case "expired":
		return l.T("invites.status_expired")
	}
	return status
}

// parsePage parses a server-rendered page with the T function registered.
func parsePage(name, src string) *template.Template {
	return template.Must(
		template.New(name).Funcs(templateFuncMap(intl.ForLocale("en"))).Parse(src),
	)
}

// languageOverride handles ?lang=xx on the root host: a shipped locale sets
// the lang cookie and redirects to the same URL without the query parameter,
// so the shell (which is static) sees the cookie on the next request. The
// redirect preserves the fragment in the browser.
func (s *server) languageOverride(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, host := s.cfg.HTTP.externalRequest(req)
		if !strings.EqualFold(host, s.cfg.HTTP.RootDomain) {
			next.ServeHTTP(w, req)
			return
		}
		q := req.URL.Query()
		if !q.Has("lang") {
			next.ServeHTTP(w, req)
			return
		}
		lang := strings.TrimSpace(q.Get("lang"))
		q.Del("lang")
		if intl.Supported(lang) {
			http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is set from the request scheme, SameSite is set below
				Name:     langCookieName,
				Value:    intl.Negotiate(lang),
				Path:     "/",
				MaxAge:   int(time.Hour * 24 * 365 / time.Second),
				SameSite: http.SameSiteLaxMode,
				Secure:   s.cfg.HTTP.isHTTPS(req),
			})
		}
		path := req.URL.Path
		if path == "" {
			path = "/"
		}
		for strings.HasPrefix(path, "//") {
			path = "/" + strings.TrimLeft(path, "/")
		}
		if !isLocalRedirectPath(path) {
			path = "/"
		}
		target := path
		if enc := q.Encode(); enc != "" {
			target += "?" + enc
		}
		http.Redirect(w, req, target, http.StatusFound)
	})
}
