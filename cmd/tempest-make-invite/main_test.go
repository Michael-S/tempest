package main

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/tokenutil"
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

func tokenFromURL(t *testing.T, url string) string {
	t.Helper()
	const prefix = "http://example.com/signup/"
	require.True(t, strings.HasPrefix(url, prefix), "URL %q", url)
	return strings.TrimPrefix(url, prefix)
}

// TestMakeInviteBootstrap covers the manual DoD of M3-02 without the
// installed database layout: the CLI creates a URL-backed invite that redeems
// exactly once, and with no admin in the database it leaves createdBy NULL.
func TestMakeInviteBootstrap(t *testing.T) {
	db := testDB(t)
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)

	url, err := createInvite(db, inviteOptions{
		Role:       types.RoleUser,
		ExpiryDays: 7,
	}, "http://example.com", now)
	require.NoError(t, err)

	token := tokenFromURL(t, url)

	tx, err := db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	inv, err := tx.InviteByToken(tokenutil.HashToken(token))
	require.NoError(t, err)
	assert.Equal(t, types.RoleUser, inv.Role)
	assert.Equal(t, "cli", inv.Note)
	assert.Equal(t, types.AccountID(""), inv.CreatedBy,
		"no admin exists, so the invite is unattributed")
	assert.Equal(t, now.Add(7*24*time.Hour).Unix(), inv.ExpiresAt.Unix())

	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:   "id_first_user",
		Role: types.RoleUser,
	}))
	role, err := tx.RedeemInvite(tokenutil.HashToken(token), "id_first_user", now)
	require.NoError(t, err, "the printed URL must redeem")
	assert.Equal(t, types.RoleUser, role)

	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:   "id_second_user",
		Role: types.RoleUser,
	}))
	_, err = tx.RedeemInvite(tokenutil.HashToken(token), "id_second_user", now)
	assert.ErrorIs(t, err, database.ErrInviteUsed,
		"the same URL must fail the second time")
}

// TestMakeInviteAttributesFirstAdmin covers the nullable createdBy rule: when
// the server already has an admin, the headless invite is attributed to it.
func TestMakeInviteAttributesFirstAdmin(t *testing.T) {
	db := testDB(t)
	now := time.Now()

	tx, err := db.Begin()
	require.NoError(t, err)
	require.NoError(t, tx.AddAccount(database.NewAccount{
		ID:   "id_admin",
		Role: types.RoleAdmin,
	}))
	require.NoError(t, tx.Commit())

	url, err := createInvite(db, inviteOptions{
		Role:       types.RoleAdmin,
		Note:       "hand to the new operator",
		ExpiryDays: 0,
	}, "https://cloud.example", now)
	require.NoError(t, err)

	tx, err = db.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	inv, err := tx.InviteByToken(tokenutil.HashToken(tokenFromURLFor(t, url, "https://cloud.example")))
	require.NoError(t, err)
	assert.Equal(t, types.RoleAdmin, inv.Role)
	assert.Equal(t, types.AccountID("id_admin"), inv.CreatedBy)
	assert.Equal(t, "hand to the new operator", inv.Note)
	assert.True(t, inv.ExpiresAt.IsZero(), "expiry-days 0 means never")
}

func tokenFromURLFor(t *testing.T, url, base string) string {
	t.Helper()
	prefix := base + "/signup/"
	require.True(t, strings.HasPrefix(url, prefix), "URL %q", url)
	return strings.TrimPrefix(url, prefix)
}

func TestMakeInviteRejectsBadInput(t *testing.T) {
	db := testDB(t)
	for _, tc := range []struct {
		name string
		opts inviteOptions
	}{
		{"invalid role", inviteOptions{Role: "superuser", ExpiryDays: 7}},
		{"negative expiry", inviteOptions{Role: types.RoleUser, ExpiryDays: -1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := createInvite(db, tc.opts, "http://example.com", time.Now())
			assert.Error(t, err)
		})
	}
}
