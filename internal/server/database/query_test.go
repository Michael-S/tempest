package database

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"math"
	"os"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/identity"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

func TestCredentialPackagesFiltersByOwner(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		assert.NoError(t, tx.AddPackage(Package{
			ID:    "pkg_alice",
			Owner: "id_alice",
		}))
		assert.NoError(t, tx.ReadyPackage("pkg_alice"))

		bobPkgs, err := tx.CredentialPackages(types.Credential{
			Type:     "dev",
			ScopedID: "Bob Dev User",
		})
		assert.NoError(t, err)
		ids := packageIDs(bobPkgs)
		assert.NotContains(t, ids, "pkg_alice",
			"another user's package must not be listed")
		assert.Contains(t, ids, "abcdef",
			"NULL owner means global and is listed")

		alicePkgs, err := tx.CredentialPackages(types.Credential{
			Type:     "dev",
			ScopedID: "Alice Dev Admin",
		})
		assert.NoError(t, err)
		assert.Contains(t, packageIDs(alicePkgs), "pkg_alice",
			"the owner sees their own package")
	})
}

func TestCredentialPackagesIncludesGlobal(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		assert.NoError(t, tx.AddPackage(Package{
			ID: "pkg_global",
		}))
		assert.NoError(t, tx.ReadyPackage("pkg_global"))

		bobPkgs, err := tx.CredentialPackages(types.Credential{
			Type:     "dev",
			ScopedID: "Bob Dev User",
		})
		assert.NoError(t, err)
		assert.Contains(t, packageIDs(bobPkgs), "pkg_global")

		// A credential the database has never seen creates a fresh visitor
		// account; global packages are visible to it as well.
		carolPkgs, err := tx.CredentialPackages(types.Credential{
			Type:     "dev",
			ScopedID: "Carol Dev Visitor",
		})
		assert.NoError(t, err)
		assert.Contains(t, packageIDs(carolPkgs), "pkg_global")
		assert.Contains(t, packageIDs(carolPkgs), "abcdef")
	})
}

func packageIDs(pkgs []Package) []string {
	ids := make([]string, len(pkgs))
	for i, pkg := range pkgs {
		ids[i] = string(pkg.ID)
	}
	return ids
}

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
			Type:     "dev",
			ScopedID: "Bob Dev User",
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

// TestAttachGrainUpsertUnion verifies that attaching the same grain to the
// same account twice unions the permission sets into one keyring row.
func TestAttachGrainUpsertUnion(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		addTestAccount(t, tx, "id_carol")

		kr := tx.AccountKeyring("id_carol")
		assert.NoError(t, kr.AttachGrain("grain123", []bool{true, false}))
		assert.NoError(t, kr.AttachGrain("grain123", []bool{false, true}))

		perms, err := tx.AccountGrainPermissions("id_carol", "grain123")
		assert.NoError(t, err)
		assert.Equal(t, []bool{true, true}, perms)
	})
}

// TestAttachGrainReusesSturdyRef verifies that a second attach does not mint
// a second sturdyRef for the same grant row (which would leak refs).
func TestAttachGrainReusesSturdyRef(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		addTestAccount(t, tx, "id_carol")

		kr := tx.AccountKeyring("id_carol")
		assert.NoError(t, kr.AttachGrain("grain123", []bool{true}))
		assert.NoError(t, kr.AttachGrain("grain123", []bool{true}))

		var count int
		err := tx.sqlTx.QueryRow(
			`SELECT count(*) FROM sturdyRefs
			WHERE grainId = 'grain123' AND ownerType = 'userkeyring' AND owner = 'id_carol'`,
		).Scan(&count)
		assert.NoError(t, err)
		assert.Equal(t, 1, count)
	})
}

// TestAllUiViewsNoDuplicates is the R8 regression: repeated attaches must not
// produce duplicate rows in the grain list.
func TestAllUiViewsNoDuplicates(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		addTestAccount(t, tx, "id_carol")

		kr := tx.AccountKeyring("id_carol")
		assert.NoError(t, kr.AttachGrain("grain123", nil))
		assert.NoError(t, kr.AttachGrain("grain123", nil))

		views, err := kr.AllUiViews()
		assert.NoError(t, err)
		assert.Equal(t, 1, len(views))
	})
}

// TestSharingTokensForGrain lists the live sharing tokens that point at a
// grain, excluding tokens for other grains and expired entries.
func TestSharingTokensForGrain(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)
		assert.NoError(t, tx.AddGrain(NewGrain{
			GrainID: "grain456",
			PkgID:   "abcdef",
			OwnerID: "id_alice",
			Title:   "Other Grain",
		}))

		_, err := tx.NewSharingToken("grain123", []bool{true, false}, "read only", time.Time{})
		assert.NoError(t, err)
		_, err = tx.NewSharingToken("grain123", []bool{false, true}, "write", time.Time{})
		assert.NoError(t, err)
		_, err = tx.NewSharingToken("grain456", []bool{true}, "other grain", time.Time{})
		assert.NoError(t, err)
		_, err = tx.NewSharingToken(
			"grain123", []bool{true}, "expired",
			time.Now().Add(-1*time.Hour),
		)
		assert.NoError(t, err)

		tokens, err := tx.SharingTokensForGrain("grain123")
		assert.NoError(t, err)
		assert.Equal(t, 2, len(tokens))

		byNote := make(map[string]SharingTokenInfo)
		for _, token := range tokens {
			assert.NotEmpty(t, token.ID)
			assert.False(t, token.CreatedAt.IsZero())
			byNote[token.Note] = token
		}
		assert.Equal(t, []bool{true, false}, byNote["read only"].Permissions)
		assert.Equal(t, []bool{false, true}, byNote["write"].Permissions)
	})
}

// TestRevokeSharingToken deletes the token and is idempotent.
func TestRevokeSharingToken(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)

		raw, err := tx.NewSharingToken("grain123", []bool{true}, "note", time.Time{})
		assert.NoError(t, err)

		tokens, err := tx.SharingTokensForGrain("grain123")
		assert.NoError(t, err)
		assert.Equal(t, 1, len(tokens))

		assert.NoError(t, tx.RevokeSharingToken(tokens[0].ID))

		tokens, err = tx.SharingTokensForGrain("grain123")
		assert.NoError(t, err)
		assert.Empty(t, tokens)

		_, err = tx.RestoreSturdyRef(SturdyRefKey{
			Token:     []byte(raw),
			OwnerType: "external-api",
		})
		assert.Error(t, err, "revoked token must not restore")

		// Revoking again is a no-op.
		assert.NoError(t, tx.RevokeSharingToken(tokensID(t, raw)))
	})
}

// tokensID returns the sha256 handle for a raw sharing token.
func tokensID(t *testing.T, raw string) []byte {
	t.Helper()
	hash := sha256.Sum256([]byte(raw))
	return hash[:]
}

// TestGrainViewInfoRoundTrip covers the cached ViewInfo accessor added for
// sharing tokens (and used by the shell to know how many permissions exist).
func TestGrainViewInfoRoundTrip(t *testing.T) {
	testWithTx(t, func(tx Tx) {
		addTestData(t, tx)

		_, ok, err := tx.GrainViewInfo("grain123")
		assert.NoError(t, err)
		assert.False(t, ok, "no cached view info before a session boots")

		_, seg := capnp.NewSingleSegmentMessage(nil)
		viewInfo, err := grain.NewRootUiView_ViewInfo(seg)
		assert.NoError(t, err)
		perms, err := viewInfo.NewPermissions(2)
		assert.NoError(t, err)
		for i := 0; i < 2; i++ {
			def := perms.At(i)
			assert.NoError(t, def.SetName(fmt.Sprintf("perm%d", i)))
		}
		assert.NoError(t, tx.SetGrainViewInfo("grain123", viewInfo))

		got, ok, err := tx.GrainViewInfo("grain123")
		assert.NoError(t, err)
		assert.True(t, ok)
		gotPerms, err := got.Permissions()
		assert.NoError(t, err)
		assert.Equal(t, 2, gotPerms.Len())
	})
}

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

// addTestAccount adds a non-admin account with a minimal profile.
func addTestAccount(t *testing.T, tx Tx, id types.AccountID) {
	t.Helper()
	assert.NoError(t, tx.AddAccount(NewAccount{
		ID:      id,
		Role:    types.RoleUser,
		Profile: testProfile(t, string(id), string(id)),
	}))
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
			ID:       "abcdef",
			Manifest: testManifest(t, 1, 0),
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
	defer func() { _ = db.Close() }()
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
