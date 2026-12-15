package servermain

import (
	"context"
	"sync"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/collection"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
)

// sessionValidity is what a GetSessions call reported, captured as plain
// booleans because the capnp struct is only valid until the call's release
// function runs.
type sessionValidity struct {
	Visitor bool
	User    bool
	Admin   bool
	IsAdmin bool
	Offline bool
}

// getSessionValidity runs ExternalApi.getSessions for cred through a real
// client and reports which capabilities were non-null.
func getSessionValidity(t *testing.T, srv *server, store session.Store, cred types.Credential) sessionValidity {
	t.Helper()
	api := external.ExternalApi_ServerToClient(externalApiImpl{
		server:       srv,
		userSession:  session.UserSession{Credential: cred, SessionID: []byte("sid")},
		sessionStore: store,
	})
	defer api.Release()
	fut, rel := api.GetSessions(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	return sessionValidity{
		Visitor: capnp.Client(res.Visitor()).IsValid(),
		User:    capnp.Client(res.User()).IsValid(),
		Admin:   capnp.Client(res.Admin()).IsValid(),
		IsAdmin: res.IsAdmin(),
		Offline: res.OfflineMode(),
	}
}

// adminClientFor returns an AdminSession capability served by the real
// implementation with cred as the caller, so tests exercise the same role
// re-check every RPC performs.
func adminClientFor(t *testing.T, srv *server, cred types.Credential) external.AdminSession {
	t.Helper()
	client := external.AdminSession_ServerToClient(adminSessionImpl{
		api: externalApiImpl{
			server:      srv,
			userSession: session.UserSession{Credential: cred, SessionID: []byte("sid")},
		},
	})
	t.Cleanup(client.Release)
	return client
}

// TestGetSessionsAdminHasAllThree is R2: an admin gets visitor, user and
// admin capabilities, because an admin is a user too.
func TestGetSessionsAdminHasAllThree(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin, devCred("root"))

	res := getSessionValidity(t, srv, store, devCred("root"))
	assert.True(t, res.Visitor, "admin gets a visitor session")
	assert.True(t, res.User, "admin is a user too")
	assert.True(t, res.Admin, "admin gets the admin capability")
	assert.True(t, res.IsAdmin)
}

// TestGetSessionsUserHasNoAdmin is R2's other half: a user gets no admin
// capability, so no user-facing API carries an admin operation.
func TestGetSessionsUserHasNoAdmin(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))

	res := getSessionValidity(t, srv, store, devCred("bob"))
	assert.True(t, res.Visitor)
	assert.True(t, res.User)
	assert.False(t, res.Admin, "a user must get no admin capability")
	assert.False(t, res.IsAdmin)
}

// TestAdminSessionRejectsNonAdmin is the defence in depth R2/R3 require: the
// capability is never handed to a user, but a forged client constructed with a
// user credential must still be refused on every method.
func TestAdminSessionRejectsNonAdmin(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))

	client := adminClientFor(t, srv, devCred("bob"))

	fut, rel := client.Stats(context.Background(), nil)
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err)
	assert.Contains(t, err.Error(), ErrAdminRequired.Error())

	roleFut, roleRel := client.SetRole(context.Background(), func(p external.AdminSession_setRole_Params) error {
		require.NoError(t, p.SetAccountId("id_bob"))
		return p.SetRole("admin")
	})
	defer roleRel()
	_, err = roleFut.Struct()
	require.Error(t, err, "a non-admin must not be able to promote anyone")

	tx := beginTestTx(t, db)
	defer tx.Rollback()
	role, err := tx.AccountRole("id_bob")
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, role, "the refused call must not change anything")
}

// TestAdminSessionSetRoleAppliesOnNextSession is R5: a role change is
// effective for the target's next connection, which re-reads the role in
// GetSessions.
func TestAdminSessionSetRoleAppliesOnNextSession(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin, devCred("root"))
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))

	require.True(t,
		getSessionValidity(t, srv, store, devCred("bob")).User,
		"bob starts with a user session")

	client := adminClientFor(t, srv, devCred("root"))
	fut, rel := client.SetRole(context.Background(), func(p external.AdminSession_setRole_Params) error {
		require.NoError(t, p.SetAccountId("id_bob"))
		return p.SetRole("visitor")
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err, "an admin may demote another account")

	res := getSessionValidity(t, srv, store, devCred("bob"))
	assert.False(t, res.User,
		"the next session must not carry the user role")
	assert.False(t, res.Admin)

	tx := beginTestTx(t, db)
	defer tx.Rollback()
	role, err := tx.AccountRole("id_bob")
	require.NoError(t, err)
	assert.Equal(t, types.RoleVisitor, role)

	rows, err := tx.ListAudit(10)
	require.NoError(t, err)
	require.NotEmpty(t, rows)
	assert.Equal(t, auditActionRole, rows[0].Action)
	assert.Equal(t, "id_bob", rows[0].Target)
	assert.Equal(t, "from=user to=visitor", rows[0].Detail)
}

// TestAdminSessionRefusesSelfRoleChange is the pitfall's rule: destructive
// self-actions are refused in the shared operation, not only in the UI.
func TestAdminSessionRefusesSelfRoleChange(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin, devCred("root"))

	client := adminClientFor(t, srv, devCred("root"))
	fut, rel := client.SetRole(context.Background(), func(p external.AdminSession_setRole_Params) error {
		require.NoError(t, p.SetAccountId("id_root"))
		return p.SetRole("user")
	})
	defer rel()
	_, err := fut.Struct()
	require.Error(t, err)
	assert.Contains(t, err.Error(), ErrAdminSelfAction.Error())

	tx := beginTestTx(t, db)
	defer tx.Rollback()
	role, err := tx.AccountRole("id_root")
	require.NoError(t, err)
	assert.Equal(t, types.RoleAdmin, role)
}

// pkgKeyRecorder records the keys a package pusher receives.
type pkgKeyRecorder struct {
	mu   sync.Mutex
	keys []string
}

func (r *pkgKeyRecorder) Upsert(_ context.Context, call collection.Pusher_upsert) error {
	keyPtr, err := call.Args().Key()
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.keys = append(r.keys, keyPtr.Text())
	r.mu.Unlock()
	return nil
}

func (r *pkgKeyRecorder) Remove(context.Context, collection.Pusher_remove) error { return nil }
func (r *pkgKeyRecorder) Clear(context.Context, collection.Pusher_clear) error   { return nil }
func (r *pkgKeyRecorder) Ready(context.Context, collection.Pusher_ready) error   { return nil }

// TestUserListPackagesExcludesForeignPackages is R4's regression: the user
// package listing shows the caller's own packages plus global ones, never
// another user's.
func TestUserListPackagesExcludesForeignPackages(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	overrideDataDirs(t)
	addTestAccountWithRole(t, db, "id_alice", types.RoleUser, devCred("alice"))
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	seedPackage(t, db, "id_alice", "pkg_alice")
	seedPackage(t, db, "", "pkg_global")

	rec := &pkgKeyRecorder{}
	user := external.UserSession_ServerToClient(userSessionImpl{
		visitor: visitorSessionImpl{
			externalApiImpl: externalApiImpl{
				server:       srv,
				userSession:  session.UserSession{Credential: devCred("bob"), SessionID: []byte("sid")},
				sessionStore: store,
			},
		},
	})
	defer user.Release()
	fut, rel := user.ListPackages(context.Background(), func(p external.UserSession_listPackages_Params) error {
		return p.SetInto(collection.Pusher_ServerToClient(rec))
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	assert.Equal(t, []string{"pkg_global"}, rec.keys,
		"only the caller's and global packages are listed")
}

// TestUserFindAccountsAllowsPrefixSearch pins the corrected R4: findAccounts
// stays prefix-capable for normal users (M2-04's named grants need it), while
// still hiding an unrelated account's email.
func TestUserFindAccountsAllowsPrefixSearch(t *testing.T) {
	db := openTestDB(t)
	srv, store := newTestServer(t, db)
	t.Cleanup(srv.Release)
	addNamedAccount(t, db, "id_alice", types.RoleUser, "Alice Example", "alice")
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))

	results := callFindAccounts(t, srv, store, devCred("bob"), "Ali")
	require.Len(t, results, 1, "a normal user may search by display-name prefix")
	assert.Equal(t, "id_alice", results[0].ID)
	assert.Empty(t, results[0].Email, "a prefix match must not reveal an email")
}

// TestAdminSessionUsersListsEveryAccount is R1/R4: the admin listing is the
// full account set, with role and disabled filled so the caller can drive
// setRole/disable.
func TestAdminSessionUsersListsEveryAccount(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin, devCred("root"))
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))

	rec := &accountRecorder{}
	client := adminClientFor(t, srv, devCred("root"))
	fut, rel := client.Users(context.Background(), func(p external.AdminSession_users_Params) error {
		return p.SetInto(collection.Pusher_ServerToClient(rec))
	})
	defer rel()
	_, err := fut.Struct()
	require.NoError(t, err)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.Len(t, rec.accounts, 2)
	for _, account := range rec.accounts {
		switch account.ID {
		case "id_root":
			assert.Equal(t, "admin", account.Role)
		case "id_bob":
			assert.Equal(t, "user", account.Role)
			assert.False(t, account.Disabled)
		default:
			t.Errorf("unexpected account %q", account.ID)
		}
	}
}

// TestAdminSessionStatsCounts is R1's stats method: real table counts, with
// disk bytes reported for the (temporary) data directories.
func TestAdminSessionStatsCounts(t *testing.T) {
	db := openTestDB(t)
	srv, _ := newTestServer(t, db)
	t.Cleanup(srv.Release)
	overrideDataDirs(t)
	addTestAccountWithRole(t, db, "id_root", types.RoleAdmin, devCred("root"))
	addTestAccountWithRole(t, db, "id_bob", types.RoleUser, devCred("bob"))
	seedPackage(t, db, "id_bob", "pkg_bob")

	tx := beginTestTx(t, db)
	addTestGrain(t, tx, "grain_bob", "id_bob")
	require.NoError(t, tx.Commit())

	client := adminClientFor(t, srv, devCred("root"))
	fut, rel := client.Stats(context.Background(), nil)
	defer rel()
	res, err := fut.Struct()
	require.NoError(t, err)
	assert.EqualValues(t, 2, res.Users())
	assert.EqualValues(t, 1, res.Grains())
	assert.EqualValues(t, 1, res.Packages())
}

// accountRecorder collects AccountInfo values pushed by AdminSession.users.
type accountRecorder struct {
	mu       sync.Mutex
	accounts []accountRecord
}

type accountRecord struct {
	ID       string
	Role     string
	Email    string
	Disabled bool
}

func (r *accountRecorder) Upsert(_ context.Context, call collection.Pusher_upsert) error {
	valPtr, err := call.Args().Value()
	if err != nil {
		return err
	}
	info := external.AccountInfo(valPtr.Struct())
	id, err := info.Id()
	if err != nil {
		return err
	}
	role, err := info.Role()
	if err != nil {
		return err
	}
	email, err := info.Email()
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.accounts = append(r.accounts, accountRecord{
		ID:       id,
		Role:     role,
		Email:    email,
		Disabled: info.Disabled(),
	})
	r.mu.Unlock()
	return nil
}

func (r *accountRecorder) Remove(context.Context, collection.Pusher_remove) error { return nil }
func (r *accountRecorder) Clear(context.Context, collection.Pusher_clear) error   { return nil }
func (r *accountRecorder) Ready(context.Context, collection.Pusher_ready) error   { return nil }
