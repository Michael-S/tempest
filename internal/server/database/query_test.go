package database

import (
	"database/sql"
	"math"
	"os"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"zenhack.net/go/tempest/capnp/identity"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// Test the CredentialAccount method
func TestCredentialAccount(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)

		id, err := tx.CredentialAccount(types.Credential{
			Type:     "dev",
			ScopedID: "Alice Dev Admin",
		})
		assert.NoError(t, err)
		assert.Equal(t, id, types.AccountID("id_alice"))

		id, err = tx.CredentialAccount(types.Credential{
			"dev",
			"Bob Dev User",
		})
		assert.NoError(t, err)
		assert.Equal(t, id, types.AccountID("id_bob"))
	})
}

func TestUiViews(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)

		views, err := tx.AccountKeyring("id_alice").AllUiViews()
		assert.NoError(t, err)

		assert.Equal(t, 1, len(views))
		assert.Equal(t, GrainInfo{
			ID:    "grain123",
			Title: "Example Grain",
			Owner: "id_alice",
		}, views[0].Grain)
		assert.Equal(t, 0, len(views[0].Permissions))
	})
}

// TestAccountGrainPermissions covers the union-of-grants semantics of
// AccountGrainPermissions, including the ErrNoGrant sentinel.
func TestAccountGrainPermissions(t *testing.T) {
	// addKeyringGrant inserts a keyring entry granting perms on grainID to
	// accountID. It bypasses Keyring.AttachGrain so that a single account can
	// hold several grants on the same grain (AttachGrain reuses the grain ID
	// as the keyring entry ID, which collides on the second attach).
	addKeyringGrant := func(t *testing.T, tx Tx, id string, accountID types.AccountID, grainID types.GrainID, perms []bool) {
		t.Helper()
		hash, err := tx.SaveSturdyRef(
			SturdyRefKey{
				Token:     tokenutil.GenToken(),
				OwnerType: "userkeyring",
				Owner:     accountID,
			},
			SturdyRefValue{
				Expires: time.Unix(math.MaxInt64, 0), // never
				GrainID: grainID,
			},
		)
		assert.NoError(t, err)
		_, err = tx.sqlTx.Exec(
			`INSERT INTO keyringEntries (id, accountId, sha256, appPermissions)
			 VALUES (?, ?, ?, ?)`,
			id, accountID, hash[:], fmtPermissions(perms),
		)
		assert.NoError(t, err)
	}

	addCarol := func(t *testing.T, tx Tx) {
		t.Helper()
		assert.NoError(t, tx.AddAccount(NewAccount{
			ID:      "id_carol",
			Role:    types.RoleUser,
			Profile: testProfile(t, "Carol", "carol"),
		}))
	}

	tests := []struct {
		name     string
		setup    func(t *testing.T, tx Tx)
		account  types.AccountID
		grain    types.GrainID
		expected []bool
		noGrant  bool
		wantErr  bool
	}{
		{
			name: "owner with no keyring entry",
			setup: func(t *testing.T, tx Tx) {
				// AddGrain attached grain123 to alice; drop that entry so the
				// owner genuinely has no grant row.
				_, err := tx.sqlTx.Exec(
					`DELETE FROM keyringEntries WHERE id = 'grain123' AND accountId = 'id_alice'`,
				)
				assert.NoError(t, err)
			},
			account: "id_alice",
			grain:   "grain123",
			noGrant: true,
		},
		{
			name: "single grant",
			setup: func(t *testing.T, tx Tx) {
				addKeyringGrant(t, tx, "grain123", "id_bob", "grain123", []bool{true, false})
			},
			account:  "id_bob",
			grain:    "grain123",
			expected: []bool{true, false},
		},
		{
			name: "union of two grants",
			setup: func(t *testing.T, tx Tx) {
				addKeyringGrant(t, tx, "grant1", "id_bob", "grain123", []bool{true, false})
				addKeyringGrant(t, tx, "grant2", "id_bob", "grain123", []bool{false, true})
			},
			account:  "id_bob",
			grain:    "grain123",
			expected: []bool{true, true},
		},
		{
			name: "different lengths",
			setup: func(t *testing.T, tx Tx) {
				addKeyringGrant(t, tx, "grant1", "id_bob", "grain123", []bool{true})
				addKeyringGrant(t, tx, "grant2", "id_bob", "grain123", []bool{false, true, true})
			},
			account:  "id_bob",
			grain:    "grain123",
			expected: []bool{true, true, true},
		},
		{
			name: "expired grant",
			setup: func(t *testing.T, tx Tx) {
				addKeyringGrant(t, tx, "grain123", "id_bob", "grain123", []bool{true})
				_, err := tx.sqlTx.Exec(
					`UPDATE sturdyRefs SET expires = 1 WHERE grainId = 'grain123' AND owner = 'id_bob'`,
				)
				assert.NoError(t, err)
			},
			account: "id_bob",
			grain:   "grain123",
			noGrant: true,
		},
		{
			name: "other grain",
			setup: func(t *testing.T, tx Tx) {
				assert.NoError(t, tx.AddGrain(NewGrain{
					GrainID: "grain456",
					PkgID:   "abcdef",
					OwnerID: "id_alice",
					Title:   "Other Grain",
				}))
				addKeyringGrant(t, tx, "grain456", "id_bob", "grain456", []bool{true})
			},
			account: "id_bob",
			grain:   "grain123",
			noGrant: true,
		},
		{
			name: "other account",
			setup: func(t *testing.T, tx Tx) {
				addCarol(t, tx)
				addKeyringGrant(t, tx, "grain123", "id_carol", "grain123", []bool{true})
			},
			account: "id_bob",
			grain:   "grain123",
			noGrant: true,
		},
		{
			name: "objectId set",
			setup: func(t *testing.T, tx Tx) {
				addKeyringGrant(t, tx, "grain123", "id_bob", "grain123", []bool{true})
				_, err := tx.sqlTx.Exec(
					`UPDATE sturdyRefs SET objectId = x'00' WHERE grainId = 'grain123' AND owner = 'id_bob'`,
				)
				assert.NoError(t, err)
			},
			account: "id_bob",
			grain:   "grain123",
			noGrant: true,
		},
		{
			name: "malformed permissions are an error, not ErrNoGrant",
			setup: func(t *testing.T, tx Tx) {
				addKeyringGrant(t, tx, "grain123", "id_bob", "grain123", []bool{true})
				_, err := tx.sqlTx.Exec(
					`UPDATE keyringEntries SET appPermissions = 'x' WHERE id = 'grain123' AND accountId = 'id_bob'`,
				)
				assert.NoError(t, err)
			},
			account: "id_bob",
			grain:   "grain123",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testWithTx(t, func(tx Tx) {
				addTestData(t, tx)
				tc.setup(t, tx)

				perms, err := tx.AccountGrainPermissions(tc.account, tc.grain)
				if tc.noGrant {
					assert.ErrorIs(t, err, ErrNoGrant)
					assert.Nil(t, perms)
					return
				}
				if tc.wantErr {
					assert.Error(t, err)
					assert.NotErrorIs(t, err, ErrNoGrant)
					return
				}
				assert.NoError(t, err)
				assert.Equal(t, tc.expected, perms)
			})
		})
	}
}

// testProfile builds an identity.Profile capnp struct for test data.
func testProfile(t *testing.T, name, handle string) identity.Profile {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	prof, err := identity.NewRootProfile(seg)
	if err != nil {
		t.Fatal(err)
	}
	displayName, err := utilcp.NewLocalizedText(seg)
	if err != nil {
		t.Fatal(err)
	}
	if err := displayName.SetDefaultText(name); err != nil {
		t.Fatal(err)
	}
	if err := prof.SetDisplayName(displayName); err != nil {
		t.Fatal(err)
	}
	if err := prof.SetPreferredHandle(handle); err != nil {
		t.Fatal(err)
	}
	return prof
}

// addTestData populates the database with some initial data.
func addTestData(t *testing.T, tx Tx) {
	t.Helper()
	accounts := []NewAccount{
		{
			ID:      "id_alice",
			Role:    types.RoleAdmin,
			Profile: testProfile(t, "Alice", "alice"),
		},
		{
			ID:      "id_bob",
			Role:    types.RoleUser,
			Profile: testProfile(t, "Bob", "bob"),
		},
	}

	credentials := []NewCredential{
		{
			AccountID: "id_alice",
			Login:     true,
			Credential: types.Credential{
				Type:     "dev",
				ScopedID: "Alice Dev Admin",
			},
		},
		{
			AccountID: "id_bob",
			Login:     true,
			Credential: types.Credential{
				Type:     "dev",
				ScopedID: "Bob Dev User",
			},
		},
	}

	packages := []Package{
		{
			ID: "abcdef",
			// FIXME: Manifest
		},
	}

	grains := []NewGrain{
		{
			GrainID: "grain123",
			PkgID:   "abcdef",
			OwnerID: "id_alice",
			Title:   "Example Grain",
		},
	}

	for _, a := range accounts {
		assert.NoError(t, tx.AddAccount(a), "Adding account: ", a)
	}
	for _, c := range credentials {
		assert.NoError(t, tx.AddCredential(c), "Adding credential: ", c)
	}
	for _, p := range packages {
		assert.NoError(t, tx.AddPackage(p), "Adding package: ", p)
		assert.NoError(t, tx.ReadyPackage(p.ID), "Readying package: ", p)
	}
	for _, g := range grains {
		assert.NoError(t, tx.AddGrain(g), "Adding grain: ", g)
	}
}

// testWithTx runs f in a fresh transaction, then commits. It fails
// the test if the commit fails.
func testWithTx(t *testing.T, f func(tx Tx)) {
	db := openTestDB(t)
	defer db.Close()
	tx, err := db.Begin()
	assert.NoError(t, err)
	defer mustCommit(t, tx)
	f(tx)
}

func mustCommit(t *testing.T, tx Tx) {
	assert.NoError(t, tx.Commit())
}

func openTestDB(t *testing.T) DB {
	// By default we just use an in-memory database, but it can be handy to
	// use an on-disk one so we can inspect it after a test failure to debug:
	dbPath := os.Getenv("TEST_DB_PATH")
	if dbPath == "" {
		dbPath = ":memory:"
	}

	sqlDB, err := sql.Open("sqlite3", dbPath)
	assert.NoError(t, err)
	db, err := InitDB(sqlDB)
	assert.NoError(t, err)
	return db
}
