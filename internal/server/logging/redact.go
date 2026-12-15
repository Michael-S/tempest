package logging

import (
	"log/slog"
	"strings"
)

// redacted is what a secret attribute renders as.
const redacted = "[REDACTED]"

// secretSuffixes are the setting-name endings that mark a credential. The
// rule is deliberately name-based: the settings schema names every secret
// with one of these suffixes (GITHUB_CLIENT_SECRET, SMTP_PASSWORD, ...), so a
// handler that logs a setting by its schema name is protected without each
// call site remembering to wrap the value.
var secretSuffixes = []string{"_SECRET", "_PASSWORD", "_KEY"}

// IsSecret reports whether name looks like a credential setting, i.e. it
// ends in _SECRET, _PASSWORD or _KEY (case-insensitive). A public key is not
// a credential: names ending in _PUBLIC_KEY are exempt even though they end
// in _KEY (APP_INDEX_PUBLIC_KEY is a trust root an admin must be able to see
// and edit in the settings page).
func IsSecret(name string) bool {
	upper := strings.ToUpper(name)
	if strings.HasSuffix(upper, "_PUBLIC_KEY") {
		return false
	}
	for _, suffix := range secretSuffixes {
		if strings.HasSuffix(upper, suffix) {
			return true
		}
	}
	return false
}

// RedactAttr is a slog ReplaceAttr hook that replaces the value of any
// attribute whose key names a secret with "[REDACTED]". Keys keep their
// original spelling; only the value is hidden, so operators still see which
// setting was involved.
func RedactAttr(_ []string, a slog.Attr) slog.Attr {
	if IsSecret(a.Key) {
		return slog.String(a.Key, redacted)
	}
	return a
}

// A Secret wraps a credential value so that no formatting path can print it:
// LogValue renders "[REDACTED]" and String too. Call Reveal at the point of
// use (an HTTP form, an SMTP auth) and nowhere else.
type Secret string

// Reveal returns the underlying credential. Every call site is visible in
// review; do not store the result in a struct field or log it.
func (s Secret) Reveal() string { return string(s) }

// String makes Secret satisfy fmt.Stringer, so %v, %s and %+v all redact.
func (s Secret) String() string { return redacted }

// LogValue makes Secret satisfy slog.LogValuer.
func (s Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// GoString hides the value under %#v as well.
func (s Secret) GoString() string { return redacted }
