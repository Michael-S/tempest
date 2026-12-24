package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/internal/capnp/system"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
)

func testDB(t *testing.T) database.DB {
	t.Helper()
	sqlDB, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	db, err := database.InitDB(sqlDB)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func addTestAccount(
	t *testing.T,
	db database.DB,
	id types.AccountID,
	role types.Role,
) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(database.NewAccount{ID: id, Role: role}))
	require.NoError(t, tx.Commit())
}

func addTestCredential(
	t *testing.T,
	db database.DB,
	id types.AccountID,
	credType types.CredentialType,
	scopedID string,
) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddCredential(database.NewCredential{
		AccountID:  id,
		Login:      true,
		Credential: types.Credential{Type: credType, ScopedID: scopedID},
	}))
	require.NoError(t, tx.Commit())
}

func TestLoadAccountsAndListOutput(t *testing.T) {
	db := testDB(t)
	addTestAccount(t, db, "id_admin", types.RoleAdmin)
	addTestCredential(t, db, "id_admin", types.DevCredential, "admin")
	addTestAccount(t, db, "id_bob", types.RoleUser)
	addTestCredential(t, db, "id_bob", types.EmailCredential, "bob@example.com")

	accounts, err := loadAccounts(db)
	require.NoError(t, err)
	require.Len(t, accounts, 2)

	var out bytes.Buffer
	printAccounts(&out, accounts)
	text := out.String()
	assert.Contains(t, text, "ID")
	assert.Contains(t, text, "LOGIN CREDENTIALS")
	assert.Contains(t, text, "id_admin")
	assert.Contains(t, text, "admin")
	assert.Contains(t, text, "dev:admin")
	assert.Contains(t, text, "id_bob")
	assert.Contains(t, text, "bob@example.com")
}

func TestResolveAccount(t *testing.T) {
	db := testDB(t)
	addTestAccount(t, db, "id_admin", types.RoleAdmin)
	addTestCredential(t, db, "id_admin", types.DevCredential, "Alice Dev")
	addTestAccount(t, db, "id_bob", types.RoleUser)
	addTestCredential(t, db, "id_bob", types.EmailCredential, "bob@example.com")

	accounts, err := loadAccounts(db)
	require.NoError(t, err)

	for _, tc := range []struct {
		name, query string
		want        types.AccountID
	}{
		{"id", "id_admin", "id_admin"},
		{"id case-insensitive", "ID_ADMIN", "id_admin"},
		{"dev credential", "Alice Dev", "id_admin"},
		{"email", "BOB@example.com", "id_bob"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveAccount(accounts, tc.query)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.ID)
		})
	}

	_, err = resolveAccount(accounts, "nobody")
	assert.Error(t, err)
}

func TestMintEmailLoginToken(t *testing.T) {
	db := testDB(t)
	now := time.Now().UTC()

	token, err := mintEmailLoginToken(db, "bob@example.com", now)
	require.NoError(t, err)
	require.NotEmpty(t, token)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	ref, err := tx.RestoreSturdyRef(database.SturdyRefKey{
		Token:     []byte(token),
		OwnerType: "external",
		Owner:     "",
	})
	require.NoError(t, err)
	assert.Equal(t, now.Add(emailLoginTokenLifetime).Unix(), ref.Expires.Unix())
	oid := system.SystemObjectId(ref.ObjectID)
	addr, err := oid.EmailLoginToken()
	require.NoError(t, err)
	assert.Equal(t, "bob@example.com", addr)
}

func TestMintSessionCookie(t *testing.T) {
	oldState := config.Localstatedir
	stateDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "sandstorm"), 0o700))
	config.SetLocalstatedir(stateDir)
	t.Cleanup(func() { config.SetLocalstatedir(oldState) })

	db := testDB(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	addTestAccount(t, db, "id_bob", types.RoleUser)
	addTestCredential(t, db, "id_bob", types.DevCredential, "bob")
	accounts, err := loadAccounts(db)
	require.NoError(t, err)
	require.Len(t, accounts, 1)

	cookie, cred, err := mintSessionCookie(db, accounts[0], now)
	require.NoError(t, err)
	assert.Equal(t, types.Credential{Type: types.DevCredential, ScopedID: "bob"}, cred)

	keys, err := session.GetKeys()
	require.NoError(t, err)
	store := session.NewStore(keys)
	var sess session.UserSession
	require.NoError(t, sess.Unseal(store, session.Payload{Data: cookie}))
	assert.Equal(t, cred, sess.Credential)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	row, err := tx.SessionByID(session.IDKey(sess.SessionID))
	require.NoError(t, err)
	assert.Equal(t, types.AccountID("id_bob"), row.AccountID)
	assert.False(t, row.Revoked())
}

func TestMintSessionCookieErrors(t *testing.T) {
	db := testDB(t)
	addTestAccount(t, db, "id_disabled", types.RoleUser)
	accounts, err := loadAccounts(db)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	accounts[0].Disabled = true

	_, _, err = mintSessionCookie(db, accounts[0], time.Now())
	assert.ErrorContains(t, err, "disabled")

	accounts[0].Disabled = false
	_, _, err = mintSessionCookie(db, accounts[0], time.Now())
	assert.ErrorContains(t, err, "no login credential")
}

func TestRunTokenPrefersEmailLink(t *testing.T) {
	db := testDB(t)
	addTestAccount(t, db, "id_bob", types.RoleUser)
	addTestCredential(t, db, "id_bob", types.EmailCredential, "bob@example.com")
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	var out, errOut bytes.Buffer
	code := runWithDB([]string{"token", "bob@example.com"}, &out, &errOut, db, now)
	require.Equal(t, 0, code, "stderr: %s", errOut.String())
	text := out.String()
	assert.Contains(t, text, "Account: id_bob (user)")
	assert.Contains(t, text, "/login/email/")
	assert.Contains(t, text, "Login token:")
}

func TestRunTokenFallsBackToSessionCookie(t *testing.T) {
	oldState := config.Localstatedir
	stateDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "sandstorm"), 0o700))
	config.SetLocalstatedir(stateDir)
	t.Cleanup(func() { config.SetLocalstatedir(oldState) })

	db := testDB(t)
	addTestAccount(t, db, "id_bob", types.RoleUser)
	addTestCredential(t, db, "id_bob", types.DevCredential, "bob")
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	var out, errOut bytes.Buffer
	code := runWithDB([]string{"token", "bob"}, &out, &errOut, db, now)
	require.Equal(t, 0, code, "stderr: %s", errOut.String())
	text := out.String()
	assert.Contains(t, text, "No email login credential")
	assert.Contains(t, text, "sandstorm-user-session=")
	assert.Contains(t, text, "dev:bob")
}

func TestRunListRejectsExtraArgs(t *testing.T) {
	db := testDB(t)
	var out, errOut bytes.Buffer
	code := runWithDB([]string{"list", "extra"}, &out, &errOut, db, time.Now())
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut.String(), "list takes no arguments")
	assert.True(t, strings.Contains(errOut.String(), "Usage:"))
}
