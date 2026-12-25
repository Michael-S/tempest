package legacy

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/database/legacy/fixturegen"
)

// TestDryRunWritesNothing covers M7-05b R2/R5: a dry run prints the summary
// (counts match a real import of the fixture) but never creates the target
// database and leaves an existing one byte-for-byte untouched.
func TestDryRunWritesNothing(t *testing.T) {
	useFixtureApps(t)
	snapshotDir := filepath.Join("testdata", "snapshot")

	t.Run("does not create the target", func(t *testing.T) {
		sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
		summary, err := Import(sqlitePath, snapshotDir, Options{DryRun: true})
		require.NoError(t, err)
		assert.Equal(t, 3, summary.Accounts)
		assert.Equal(t, 5, summary.Credentials)
		assert.Equal(t, 2, summary.Packages)
		assert.Equal(t, 3, summary.Grains)
		assert.Equal(t, 2, summary.Grants)
		assert.Equal(t, 1, summary.Invites)

		_, statErr := os.Stat(sqlitePath)
		assert.True(t, os.IsNotExist(statErr), "a dry run must not create the target database")
	})

	t.Run("does not modify an existing database", func(t *testing.T) {
		sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
		importOK(t, sqlitePath, snapshotDir)
		before, err := os.ReadFile(sqlitePath)
		require.NoError(t, err)

		// The dry run runs against an in-memory copy, so it reports what a
		// real import would do without opening (or refusing) the target.
		summary, err := Import(sqlitePath, snapshotDir, Options{DryRun: true})
		require.NoError(t, err)
		assert.Equal(t, 3, summary.Accounts)

		after, err := os.ReadFile(sqlitePath)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(before, after), "a dry run must not modify the target database")

		// A real import into the populated database is still refused.
		_, err = Import(sqlitePath, snapshotDir, Options{})
		assert.ErrorIs(t, err, database.ErrDatabaseNotEmpty)
	})
}

// TestSummaryCounts covers M7-05b R1/R6: the summary renders the fixture's
// counts in the documented shape, the verification expectation computed from
// the snapshot agrees with the imported counts, and the dry-run rendering adds
// the closing line.
func TestSummaryCounts(t *testing.T) {
	useFixtureApps(t)
	snapshotDir := filepath.Join("testdata", "snapshot")
	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	summary := importOK(t, sqlitePath, snapshotDir)

	out := summary.Format(false)
	for _, want := range []string{
		"users: 3 (1 admin, 2 users)\n",
		"credentials: 5 (dev 1, email 2, github 1, google 1)\n",
		"packages: 2\n",
		"grains: 3 (grants: 2)\n",
		"invites: 1\n",
		"apiTokens: 1\n",
		"orgs: 0\n",
		"publishedSites: 1\n",
		"warnings: 0\n",
	} {
		assert.Contains(t, out, want)
	}
	assert.NotContains(t, out, "dry-run:")

	assert.Contains(t, summary.Format(true), "dry-run: no changes written\n")

	// The independent expectation pass computed from the snapshot must agree
	// with what the importer inserted; this is the verification Import runs
	// before committing.
	expected, err := expectedCounts(snapshotDir)
	require.NoError(t, err)
	assert.Equal(t, summary.Accounts, expected.Accounts)
	assert.Equal(t, summary.Admins, expected.Admins)
	assert.Equal(t, summary.Users, expected.Users)
	assert.Equal(t, summary.Visitors, expected.Visitors)
	assert.Equal(t, summary.Credentials, expected.Credentials)
	assert.Equal(t, summary.CredentialTypes, expected.CredentialTypes)
	assert.Equal(t, summary.Packages, expected.Packages)
	assert.Equal(t, summary.Grains, expected.Grains)
	assert.Equal(t, summary.Grants, expected.Grants)
	assert.Equal(t, summary.Invites, expected.Invites)
	assert.Equal(t, summary.APITokens, expected.APITokens)
	assert.Equal(t, summary.Orgs, expected.Orgs)
	assert.Equal(t, summary.PublishedSites, expected.PublishedSites)
	assert.NoError(t, verifyCounts(expected, summary))
}

// TestVerificationMismatchFailsImport covers M7-05b R1/R5: when the rows an
// import inserted disagree with the counts derived from the snapshot,
// Import returns a verification error, rolls the whole import back, and
// leaves the database empty for a later retry.
func TestVerificationMismatchFailsImport(t *testing.T) {
	useFixtureApps(t)
	snapshotDir := filepath.Join("testdata", "snapshot")
	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")

	expected, err := expectedCounts(snapshotDir)
	require.NoError(t, err)
	wrong := expected
	wrong.Grains++ // the snapshot has 3 grains, but the importer will insert 3

	summary, err := importWithExpectation(sqlitePath, snapshotDir, Options{},
		func(string) (Summary, error) { return wrong, nil })
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrVerificationMismatch)
	assert.Contains(t, err.Error(), "grains: expected 4, imported 3")
	assert.Zero(t, summary.Accounts, "a failed verification must not report imported rows")

	// Nothing was committed: every table the importer fills is still empty.
	db, err := database.OpenPath(sqlitePath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.Begin()
	require.NoError(t, err)
	counts, err := tx.ImportCounts()
	require.NoError(t, err)
	assert.Zero(t, counts.Accounts)
	assert.Zero(t, counts.Credentials)
	assert.Zero(t, counts.Packages)
	assert.Zero(t, counts.Grains)
	assert.Zero(t, counts.Grants)
	assert.Zero(t, counts.Invites)
	require.NoError(t, tx.Rollback())

	// Because the rollback left no rows, a normal import into the same
	// database now succeeds.
	summary = importOK(t, sqlitePath, snapshotDir)
	assert.Equal(t, 3, summary.Grains)
}

// TestSummaryRedactsSecrets covers M7-05b R6: the rendered summary never
// carries credentials, invite tokens, API token secrets or their hashes; it
// only reports counts and warning text, and warnings name the service, not
// the identifier or secret.
func TestSummaryRedactsSecrets(t *testing.T) {
	useFixtureApps(t)
	snapshotDir := filepath.Join("testdata", "snapshot")
	sqlitePath := filepath.Join(t.TempDir(), "tempest.sqlite3")
	summary := importOK(t, sqlitePath, snapshotDir)
	out := summary.Format(false)

	apiHash := sha256.Sum256([]byte(fixturegen.APIToken))
	inviteHash := sha256.Sum256([]byte(fixturegen.InviteToken))
	for _, secret := range []string{
		fixturegen.InviteToken,
		fixturegen.APIToken,
		base64.StdEncoding.EncodeToString(apiHash[:]),
		base64.StdEncoding.EncodeToString(inviteHash[:]),
		"bob@example.com",
		"carol@example.com",
		"ada@example.com",
		"google-sub-ada-001",
		"424242",
	} {
		assert.NotContains(t, out, secret, "the summary must not reveal %q", secret)
	}

	// A skipped item's warning names what was skipped without leaking the
	// credential's identifier or secret.
	secretSnap := t.TempDir()
	writeCollection(t, secretSnap, "users",
		bson.M{
			"_id":              "acc_saml",
			"type":             "account",
			"signupKey":        true,
			"profile":          bson.M{"name": "Saml User", "handle": "samluser"},
			"loginCredentials": []bson.M{{"id": "cred_saml"}},
		},
		bson.M{
			"_id":  "cred_saml",
			"type": "credential",
			"services": bson.M{"saml": bson.M{
				"id":    "secret-saml-id",
				"email": "samluser@example.com",
			}},
		},
	)
	writeCollection(t, secretSnap, "packages")
	writeCollection(t, secretSnap, "grains")

	sqlitePath = filepath.Join(t.TempDir(), "tempest.sqlite3")
	summary, err := Import(sqlitePath, secretSnap, Options{})
	require.NoError(t, err)
	require.Len(t, summary.Warnings, 1)
	out = summary.Format(false)
	assert.Contains(t, out, "warnings: 1")
	assert.Contains(t, out, "saml")
	assert.NotContains(t, out, "secret-saml-id")
	assert.NotContains(t, out, "samluser@example.com")
}

// TestVerificationComparesEveryCount exercises the summary fields the
// verification pass compares, so a mismatch names the exact category. It keeps
// the compared field list in one place.
func TestVerificationComparesEveryCount(t *testing.T) {
	base := Summary{
		Accounts:        2,
		Admins:          1,
		Users:           1,
		Credentials:     2,
		CredentialTypes: map[types.CredentialType]int{types.DevCredential: 1, types.EmailCredential: 1},
		Packages:        2,
		Grains:          3,
		Grants:          2,
		Invites:         1,
		APITokens:       1,
		Orgs:            1,
		PublishedSites:  1,
	}
	require.NoError(t, verifyCounts(base, base))

	// Each field participates in the comparison.
	mutations := []struct {
		name   string
		mutate func(*Summary)
	}{
		{"accounts", func(s *Summary) { s.Accounts++ }},
		{"admins", func(s *Summary) { s.Admins++ }},
		{"users", func(s *Summary) { s.Users++ }},
		{"visitors", func(s *Summary) { s.Visitors++ }},
		{"credentials", func(s *Summary) { s.Credentials++ }},
		{"credentials[email]", func(s *Summary) { s.CredentialTypes[types.EmailCredential]++ }},
		{"packages", func(s *Summary) { s.Packages++ }},
		{"grains", func(s *Summary) { s.Grains++ }},
		{"grants", func(s *Summary) { s.Grants++ }},
		{"invites", func(s *Summary) { s.Invites++ }},
		{"apiTokens", func(s *Summary) { s.APITokens++ }},
		{"orgs", func(s *Summary) { s.Orgs++ }},
		{"publishedSites", func(s *Summary) { s.PublishedSites++ }},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			actual := base
			actual.CredentialTypes = map[types.CredentialType]int{}
			for k, v := range base.CredentialTypes {
				actual.CredentialTypes[k] = v
			}
			tc.mutate(&actual)
			err := verifyCounts(base, actual)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrVerificationMismatch)
		})
	}
}
