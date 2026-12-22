package servermain

import (
	"os"
	"testing"
)

// TestMain enables dev login for the package's tests (most fixtures log in
// through /login/dev). Without a package-level env var, newTestServerWithHTTP
// falls back to t.Setenv, which panics when a parallel test calls it (for
// example TestShellIndexServesJSDocument).
func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv("DEV_LOGIN_ENABLED"); !ok {
		os.Setenv("DEV_LOGIN_ENABLED", "true")
	}
	os.Exit(m.Run())
}
