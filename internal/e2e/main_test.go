package e2e

import (
	"os"
	"testing"
)

// TestMain enables the dev login for the package: the journey tests sign in
// through POST /login/dev, and DEV_LOGIN_ENABLED defaults to false.
func TestMain(m *testing.M) {
	os.Setenv("DEV_LOGIN_ENABLED", "true")
	os.Exit(m.Run())
}
