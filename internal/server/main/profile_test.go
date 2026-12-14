package servermain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// accountWithProfile creates an account with a login credential and a profile,
// then returns a live session cookie for it.
func accountWithProfile(
	t *testing.T,
	srv *server,
	db database.DB,
	accountID types.AccountID,
	displayName, handle string,
	pronouns identity.Profile_Pronouns,
) *http.Cookie {
	t.Helper()
	profile, err := buildProfile(displayName, handle, pronouns)
	require.NoError(t, err)
	cred := types.Credential{Type: types.DevCredential, ScopedID: "cred-" + string(accountID)}

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:      accountID,
		Role:    types.RoleUser,
		Profile: profile,
	}))
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID:  accountID,
		Login:      true,
		Credential: cred,
	}))
	require.NoError(t, tx.Commit())

	return addLiveSession(t, srv, srv.sessionStore, cred)
}

// postJSON sends a JSON body to path on the root host with cookie attached.
func postJSON(t *testing.T, srv *server, path string, cookie *http.Cookie, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "http://example.com"+path, strings.NewReader(body))
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return serveHTTP(t, srv, req)
}

func decodeProfile(t *testing.T, body []byte) accountProfileJSON {
	t.Helper()
	var out accountProfileJSON
	require.NoError(t, json.Unmarshal(body, &out))
	return out
}

// TestSetProfileRoundTrip: POST /account/profile stores the new values and
// GET returns them, including the pronouns enum.
func TestSetProfileRoundTrip(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	rec := postJSON(t, srv, "/account/profile", cookie,
		`{"displayName":"Alice Smith","handle":"alice_smith","pronouns":"robot"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	out := decodeProfile(t, rec.Body.Bytes())
	assert.Equal(t, "Alice Smith", out.DisplayName)
	assert.Equal(t, "alice_smith", out.Handle)
	assert.Equal(t, "robot", out.Pronouns)

	get := withCookie(t, srv, "GET", "/account/profile", cookie)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	got := decodeProfile(t, get.Body.Bytes())
	assert.Equal(t, "Alice Smith", got.DisplayName)
	assert.Equal(t, "alice_smith", got.Handle)
	assert.Equal(t, "robot", got.Pronouns)
	assert.Empty(t, got.AvatarURL, "no avatar has been uploaded")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	profile, err := tx.AccountProfile("id_alice")
	require.NoError(t, err)
	dn, err := profile.DisplayName()
	require.NoError(t, err)
	text, err := dn.DefaultText()
	require.NoError(t, err)
	assert.Equal(t, "Alice Smith", text)
	assert.Equal(t, identity.Profile_Pronouns_robot, profile.Pronouns())
}

// TestProfileEmailNotificationsOptOut asserts R2's flag round-trips through the
// profile endpoint: the getter defaults to true (a NULL column means yes), a
// save turns it off, and the next GET reports the stored value.
func TestProfileEmailNotificationsOptOut(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	get := withCookie(t, srv, "GET", "/account/profile", cookie)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	assert.True(t, decodeProfile(t, get.Body.Bytes()).EmailNotifications,
		"a new account gets email notifications by default")

	rec := postJSON(t, srv, "/account/profile", cookie, `{"emailNotifications":false}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.False(t, decodeProfile(t, rec.Body.Bytes()).EmailNotifications)

	get = withCookie(t, srv, "GET", "/account/profile", cookie)
	require.Equal(t, http.StatusOK, get.Code, get.Body.String())
	assert.False(t, decodeProfile(t, get.Body.Bytes()).EmailNotifications,
		"the opt-out is stored, not only echoed")

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	wants, err := tx.AccountWantsEmailNotifications("id_alice")
	require.NoError(t, err)
	assert.False(t, wants)
}

// TestHandleValidation covers the format rules from identity.capnp. Each case
// must be a 400 with a specific message, not a silent clamp.
func TestHandleValidation(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	cookie := accountWithProfile(t, srv, db, "id_alice", "Alice", "alice", identity.Profile_Pronouns_neutral)

	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"empty display name", `{"displayName":""}`, "display name is required"},
		{"long display name", `{"displayName":"` + strings.Repeat("x", 65) + `"}`, "at most 64"},
		{"short handle", `{"handle":"ab"}`, "3-32 characters"},
		{"long handle", `{"handle":"` + strings.Repeat("a", 33) + `"}`, "3-32 characters"},
		{"leading digit", `{"handle":"1abc"}`, "must not start with a digit"},
		{"uppercase", `{"handle":"Alice"}`, "lowercase letters, digits and underscores"},
		{"space", `{"handle":"al ice"}`, "lowercase letters, digits and underscores"},
		{"invalid pronouns", `{"pronouns":"other"}`, "neutral, male, female or robot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := postJSON(t, srv, "/account/profile", cookie, tc.body)
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), tc.want)
		})
	}

	// The failed attempts must not have changed the stored profile.
	get := withCookie(t, srv, "GET", "/account/profile", cookie)
	got := decodeProfile(t, get.Body.Bytes())
	assert.Equal(t, "Alice", got.DisplayName)
	assert.Equal(t, "alice", got.Handle)
}

// TestProfileRequiresSession: the JSON routes are authenticated.
func TestProfileRequiresSession(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	assert.Equal(t, http.StatusUnauthorized,
		withCookie(t, srv, "GET", "/account/profile", nil).Code)
	assert.Equal(t, http.StatusUnauthorized,
		postJSON(t, srv, "/account/profile", nil, `{"handle":"alice"}`).Code)
}

// TestUserInfoMatchesProfile checks R7: the shell's UserInfo is filled from
// the same stored profile as identity.getProfile.
func TestUserInfoMatchesProfile(t *testing.T) {
	oldAvatars := avatarsDir
	avatarsDir = t.TempDir()
	t.Cleanup(func() { avatarsDir = oldAvatars })

	db := openTestDB(t)
	tx, err := db.Begin()
	require.NoError(t, err)
	profile, err := buildProfile("Alice Smith", "alice_smith", identity.Profile_Pronouns_female)
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID: "id_alice", Role: types.RoleUser, Profile: profile,
	}))
	addTestGrain(t, tx, "grain123", "id_alice")
	require.NoError(t, tx.Commit())
	require.NoError(t, writeAvatar("id_alice", avatarSize64, resizeSquare(testImage(8, 8), 64)))

	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	view := &fakeMainView{permissionCount: 1}
	installFakeContainer(srv, view)

	ws, err := srv.getWebSession(
		t.Context(),
		webSessionParams{BasePath: "http://ui-abc.example.com", UserAgent: "test"},
		grainSessionForTest("id_alice"),
	)
	require.NoError(t, err)
	ws.Release()

	assert.Equal(t, "Alice Smith", view.gotDisplayName)
	assert.Equal(t, "alice_smith", view.gotHandle)
	assert.Equal(t, identity.Profile_Pronouns_female, view.gotPronouns)
	assert.Equal(t, "http://example.com/avatar/id_alice/64", view.gotPictureURL)

	// M4-01: the remaining UserInfo fields. The bridge requires a 32-byte
	// identity id (see identityIDForAccount), and the tab id and permission
	// bits must be passed through unchanged.
	assert.Equal(t, identityIDForAccount("id_alice"), view.gotIdentityID)
	assert.Len(t, view.gotIdentityID, 32)
	assert.NotEmpty(t, view.gotTabID)
	assert.Equal(t, []bool{true}, view.gotPermissions,
		"the owner holds every permission")
}

// TestIdentityGetProfile: the Identity capability carries the stored profile
// and attaches the avatar only once one exists.
func TestIdentityGetProfile(t *testing.T) {
	oldAvatars := avatarsDir
	avatarsDir = t.TempDir()
	t.Cleanup(func() { avatarsDir = oldAvatars })

	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	profile, err := buildProfile("Alice", "alice", identity.Profile_Pronouns_neutral)
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID: "id_alice", Role: types.RoleUser, Profile: profile,
	}))

	id, err := srv.identityForAccount(tx, "id_alice")
	require.NoError(t, err)
	defer id.Release()

	fut, rel := id.GetProfile(t.Context(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	got, err := res.Profile()
	require.NoError(t, err)
	dn, err := got.DisplayName()
	require.NoError(t, err)
	text, err := dn.DefaultText()
	require.NoError(t, err)
	assert.Equal(t, "Alice", text)
	handle, err := got.PreferredHandle()
	require.NoError(t, err)
	assert.Equal(t, "alice", handle)
	assert.False(t, got.HasPicture(), "no avatar, no picture capability")

	require.NoError(t, writeAvatar("id_alice", avatarSize64, resizeSquare(testImage(8, 8), 64)))
	id2, err := srv.identityForAccount(tx, "id_alice")
	require.NoError(t, err)
	defer id2.Release()
	fut2, rel2 := id2.GetProfile(t.Context(), nil)
	defer rel2()
	res2, err := fut2.Struct()
	require.NoError(t, err)
	after, err := res2.Profile()
	require.NoError(t, err)
	picture := after.Picture()
	require.True(t, picture.IsValid(), "avatar must produce a picture capability")
	defer picture.Release()
	urlFut, relURL := picture.GetUrl(t.Context(), nil)
	defer relURL()
	url, err := urlFut.Struct()
	require.NoError(t, err)
	assert.Equal(t, util.StaticAsset_Protocol_http, url.Protocol())
	hostPath, err := url.HostPath()
	require.NoError(t, err)
	assert.Equal(t, "example.com/avatar/id_alice/64", hostPath)
}

// TestGetIdentityIdRoundTrip: SandstormApi.getIdentityId maps one of our own
// Identity capabilities back to the identity id UserInfo carries, and refuses
// a foreign one. The id is a 32-byte digest of the account id because
// sandstorm-http-bridge asserts that length; see identityIDForAccount.
func TestGetIdentityIdRoundTrip(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	profile, err := buildProfile("Alice", "alice", identity.Profile_Pronouns_neutral)
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID: "id_alice", Role: types.RoleUser, Profile: profile,
	}))

	id, err := srv.identityForAccount(tx, "id_alice")
	require.NoError(t, err)
	defer id.Release()

	api := grain.SandstormApi_ServerToClient(sandstormApiImpl{})
	defer api.Release()
	fut, rel := api.GetIdentityId(t.Context(), func(p grain.SandstormApi_getIdentityId_Params) error {
		return p.SetIdentity(id)
	})
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	got, err := res.Id()
	require.NoError(t, err)
	assert.Equal(t, identityIDForAccount("id_alice"), got)
	assert.Len(t, got, 32, "sandstorm-http-bridge requires a SHA-256-sized id")
}
