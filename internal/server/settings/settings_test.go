package settings

import (
	"strings"
	"testing"
)

func TestValidateAppIndexFormat(t *testing.T) {
	for _, ok := range []string{AppIndexFormatSigned, AppIndexFormatSandstormMarket} {
		if err := Validate("APP_INDEX_FORMAT", ok); err != nil {
			t.Errorf("Validate(APP_INDEX_FORMAT, %q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "legacy", "SIGNED", "sandstorm_market"} {
		err := Validate("APP_INDEX_FORMAT", bad)
		if err == nil {
			t.Errorf("Validate(APP_INDEX_FORMAT, %q) = nil, want error", bad)
			continue
		}
		if !strings.Contains(err.Error(), "APP_INDEX_FORMAT") {
			t.Errorf("Validate(APP_INDEX_FORMAT, %q) error %q does not name the setting", bad, err)
		}
	}
}

func TestGetBool(t *testing.T) {
	// TRUST_PROXY declares default = false, so an unset variable must not
	// fall through to ParseBool("") (which would panic).
	if Environ.GetBool("TRUST_PROXY") {
		t.Fatal("TRUST_PROXY default should be false")
	}
	// ALLOW_PRIVATE_NETWORK is the same shape: off unless set.
	if Environ.GetBool("ALLOW_PRIVATE_NETWORK") {
		t.Fatal("ALLOW_PRIVATE_NETWORK default should be false")
	}
	// INSTALL_URL_ALLOW_PRIVATE_NETWORK is off unless set, so install-by-URL
	// keeps refusing private hosts by default.
	if Environ.GetBool("INSTALL_URL_ALLOW_PRIVATE_NETWORK") {
		t.Fatal("INSTALL_URL_ALLOW_PRIVATE_NETWORK default should be false")
	}
	// DEV_LOGIN_ENABLED is off unless set: /login/dev is passwordless.
	if Environ.GetBool("DEV_LOGIN_ENABLED") {
		t.Fatal("DEV_LOGIN_ENABLED default should be false")
	}

	for _, tc := range []struct {
		val  string
		want bool
	}{
		{"1", true},
		{"true", true},
		{"TRUE", true},
		{"0", false},
		{"false", false},
	} {
		t.Setenv("TRUST_PROXY", tc.val)
		if got := Environ.GetBool("TRUST_PROXY"); got != tc.want {
			t.Errorf("GetBool(TRUST_PROXY=%q) = %v, want %v", tc.val, got, tc.want)
		}
	}
}
