//go:build linux

package servermain

// End-to-end identity-header test. It starts a real sandbox and needs the
// installed launcher, so it shares sandbox_privileged_test.go's environment
// gate: TEMPEST_PRIVILEGED_TESTS=1 plus `make install`.

import (
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/common/types"
)

// TestWhoAmIShowsBridgeHeaders is M4-01 R8. The app runs under
// sandstorm-http-bridge, so it observes X-Sandstorm-* headers that Tempest
// never writes: the bridge derives them from the UserInfo passed to
// newSession. startSandbox opens a session as the grain's owner, so every
// permission is granted and the permissions header is the app's one
// permission name.
func TestWhoAmIShowsBridgeHeaders(t *testing.T) {
	requireSandboxEnvironment(t)
	f := startSandbox(t)

	var headers map[string]string
	f.getJSON(t, "/whoami", &headers)
	require.NotEmpty(t, headers, "the app saw no X-Sandstorm-* headers; "+
		"is the bundle running under sandstorm-http-bridge?")

	// The bridge hex-encodes the first 16 bytes of the 32-byte identity id
	// (textIdentityId in sandstorm-http-bridge.c++). This asserts the app
	// sees a UserInfo.identityId that hashes to the account, in the shape
	// the bridge requires.
	id := identityIDForAccount(types.AccountID("id_sandbox"))
	require.Len(t, id, 32)
	assert.Equal(t, hex.EncodeToString(id[:16]), headers["X-Sandstorm-User-Id"])

	// test-app declares exactly one permission, "editor" (see
	// cmd/test-app/sandstorm-pkgdef.capnp); the owner holds it.
	assert.Equal(t, "editor", headers["X-Sandstorm-Permissions"])

	// The tab id is minted by getWebSession when the cookie carries none,
	// and must never reach the app empty.
	assert.NotEmpty(t, headers["X-Sandstorm-Tab-Id"])
}
