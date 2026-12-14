package settings

import "testing"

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
