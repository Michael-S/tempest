// Package fixturegen writes the deterministic, anonymised Sandstorm snapshot
// fixture used by the legacy importer tests (M7-05a).
//
// Committing a real Sandstorm snapshot would be a privacy risk, so the fixture
// is generated from the fixed documents below. The committed files under
// internal/server/database/legacy/testdata are the generated output, and
// TestImportFixtureIsDeterministic regenerates them and compares bytes.
package fixturegen

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"time"

	"capnproto.org/go/capnp/v3"
	"go.mongodb.org/mongo-driver/bson"
	spk "zenhack.net/go/tempest/capnp/package"
)

// Fixture identities and secrets. Tests reference these constants instead of
// repeating the literals; changing a value changes the committed fixture.
const (
	AdminAccountID = "acc_admin_000000000001"
	BobAccountID   = "acc_user1_000000000001"
	CarolAccountID = "acc_user2_000000000002"

	AdminDevCredentialID    = "cred_admin_dev_00001" //nolint:gosec // fixture identifier, not a credential
	AdminGoogleCredentialID = "cred_admin_google01"  //nolint:gosec // fixture identifier, not a credential
	BobEmailCredentialID    = "cred_user1_email01"   //nolint:gosec // fixture identifier, not a credential
	BobGitHubCredentialID   = "cred_user1_github1"   //nolint:gosec // fixture identifier, not a credential
	CarolEmailCredentialID  = "cred_user2_email02"   //nolint:gosec // fixture identifier, not a credential

	AlphaPackageID = "pkg_fixture_alpha_0001"
	BetaPackageID  = "pkg_fixture_beta__0002"

	AlphaAppID = "alphaalphaalphaalphaalphaalphaalphaalphaalphaalphaal"
	BetaAppID  = "betabetabetabetabetabetabetabetabetabetabetabetabeta"

	AlphaGrainID = "grain_fixture_00000001"
	BetaGrainID  = "grain_fixture_00000002"
	GammaGrainID = "grain_fixture_00000003"

	BetaPublicID = "pub_fixture_site_00001"

	InviteToken = "fixture-invite-token-001"
	APIToken    = "fixture-api-token-001" //nolint:gosec // fixture token, not a credential
)

// Fixed timestamps keep the BSON output identical on every run.
var (
	BaseTime     = time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	UpdatedTime  = time.Date(2024, 5, 7, 7, 8, 9, 0, time.UTC)
	GrantTime    = time.Date(2024, 5, 8, 7, 8, 9, 0, time.UTC)
	InviteTime   = time.Date(2024, 5, 9, 7, 8, 9, 0, time.UTC)
	APITokenTime = time.Date(2024, 5, 10, 7, 8, 9, 0, time.UTC)
)

// e is a keyed bson.E constructor: the ordered documents below must not use
// unkeyed struct literals (go vet rejects them).
func e(key string, value any) bson.E {
	return bson.E{Key: key, Value: value}
}

// WriteFixture writes the snapshot collections into snapshotDir and the
// unpacked package manifests into appsDir. Both directories are created if
// needed; files already there are overwritten.
//
// WriteFixture only writes files: it never imports or touches a database.
func WriteFixture(snapshotDir, appsDir string) error {
	if err := os.MkdirAll(snapshotDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(appsDir, 0o755); err != nil {
		return err
	}

	// users: three accounts (one admin, two users) and the credentials that
	// link them. This covers all four supported credential services (dev,
	// email, google, github).
	users := []bson.D{
		{
			e("_id", AdminAccountID),
			e("type", "account"),
			e("isAdmin", true),
			e("signupKey", true),
			e("profile", bson.D{
				e("name", "Ada Admin"),
				e("handle", "ada"),
				e("pronoun", "female"),
			}),
			e("loginCredentials", bson.A{
				bson.D{e("id", AdminDevCredentialID)},
				bson.D{e("id", AdminGoogleCredentialID)},
			}),
		},
		{
			e("_id", AdminDevCredentialID),
			e("type", "credential"),
			e("services", bson.D{e("dev", bson.D{e("name", "Ada Admin")})}),
		},
		{
			e("_id", AdminGoogleCredentialID),
			e("type", "credential"),
			e("services", bson.D{e("google", bson.D{
				e("id", "google-sub-ada-001"),
				e("email", "ada@example.com"),
				e("verified_email", true),
				e("name", "Ada Admin"),
			})}),
		},
		{
			e("_id", BobAccountID),
			e("type", "account"),
			e("signupKey", true),
			e("profile", bson.D{
				e("name", "Bob Builder"),
				e("handle", "bob"),
				e("pronoun", "male"),
			}),
			e("loginCredentials", bson.A{
				bson.D{e("id", BobEmailCredentialID)},
				bson.D{e("id", BobGitHubCredentialID)},
			}),
		},
		{
			e("_id", BobEmailCredentialID),
			e("type", "credential"),
			e("services", bson.D{e("email", bson.D{e("email", "bob@example.com")})}),
		},
		{
			e("_id", BobGitHubCredentialID),
			e("type", "credential"),
			e("services", bson.D{e("github", bson.D{
				e("id", int32(424242)),
				e("username", "bob"),
			})}),
		},
		{
			e("_id", CarolAccountID),
			e("type", "account"),
			e("signupKey", true),
			e("profile", bson.D{
				e("name", "Carol Coder"),
				e("handle", "carol"),
				e("pronoun", "neutral"),
			}),
			e("loginCredentials", bson.A{
				bson.D{e("id", CarolEmailCredentialID)},
			}),
		},
		{
			e("_id", CarolEmailCredentialID),
			e("type", "credential"),
			e("services", bson.D{e("email", bson.D{e("email", "carol@example.com")})}),
		},
	}

	// packages: two distinct apps. Their versions come from the manifests on
	// disk (2/0 and 5/1), not from the Mongo documents.
	packages := []bson.D{
		{
			e("_id", AlphaPackageID),
			e("appId", AlphaAppID),
			e("createdAt", BaseTime),
			e("updatedAt", UpdatedTime),
		},
		{
			e("_id", BetaPackageID),
			e("appId", BetaAppID),
			e("createdAt", BaseTime),
		},
	}

	// grains: three grains. Alpha is the shared one; it has three permissions
	// and two roles so grants can carry different permission sets. Beta has a
	// public id (M6-02 published-site parity); Gamma belongs to a non-admin.
	grains := []bson.D{
		{
			e("_id", AlphaGrainID),
			e("packageId", AlphaPackageID),
			e("title", "Alpha Shared"),
			e("userId", AdminAccountID),
			e("cachedViewInfo", bson.D{
				e("permissions", bson.A{
					bson.D{e("name", "read")},
					bson.D{e("name", "write")},
					bson.D{e("name", "admin")},
				}),
				e("roles", bson.A{
					bson.D{
						e("title", bson.D{e("defaultText", "viewer")}),
						e("permissions", bson.A{true, false, false}),
					},
					bson.D{
						e("title", bson.D{e("defaultText", "editor")}),
						e("permissions", bson.A{true, true, false}),
					},
				}),
			}),
		},
		{
			e("_id", BetaGrainID),
			e("packageId", BetaPackageID),
			e("title", "Beta Published"),
			e("userId", AdminAccountID),
			e("publicId", BetaPublicID),
		},
		{
			e("_id", GammaGrainID),
			e("packageId", BetaPackageID),
			e("title", "Bob's Notes"),
			e("userId", BobAccountID),
		},
	}

	// apiTokens: two named shares on Alpha with different permission sets
	// (Bob gets the viewer role, Carol gets all access), plus one valid
	// webkey API token (M6-03a parity).
	tokenSum := sha256.Sum256([]byte(APIToken))
	apiTokens := []bson.D{
		{
			e("_id", "fixture-share-token-bob"),
			e("grainId", AlphaGrainID),
			e("accountId", AdminAccountID),
			e("owner", bson.D{e("user", bson.D{e("accountId", BobAccountID)})}),
			e("roleAssignment", bson.D{e("roleId", int32(0))}),
			e("created", GrantTime),
		},
		{
			e("_id", "fixture-share-token-carol"),
			e("grainId", AlphaGrainID),
			e("accountId", AdminAccountID),
			e("owner", bson.D{e("user", bson.D{e("accountId", CarolAccountID)})}),
			e("roleAssignment", bson.D{e("allAccess", nil)}),
			e("created", GrantTime.Add(time.Minute)),
		},
		{
			e("_id", base64.StdEncoding.EncodeToString(tokenSum[:])),
			e("grainId", AlphaGrainID),
			e("accountId", AdminAccountID),
			e("petname", "fixture api token"),
			e("owner", bson.D{e("webkey", nil)}),
			e("forSharing", false),
			e("roleAssignment", bson.D{e("roleId", int32(0))}),
			e("created", APITokenTime),
		},
	}

	// signupKeys: one unused invite key. Its plaintext _id is the token; the
	// importer stores only sha256(_id).
	signupKeys := []bson.D{
		{
			e("_id", InviteToken),
			e("note", "fixture invite"),
			e("email", "invitee@example.com"),
			e("created", InviteTime),
		},
	}

	// Fixed write order: collections and manifests must be byte-identical
	// across runs.
	collections := []struct {
		name string
		docs []bson.D
	}{
		{"users", users},
		{"packages", packages},
		{"grains", grains},
		{"apiTokens", apiTokens},
		{"signupKeys", signupKeys},
	}
	for _, c := range collections {
		if err := writeCollection(snapshotDir, c.name, c.docs); err != nil {
			return err
		}
	}

	if err := writeManifest(appsDir, AlphaPackageID, 2, 0); err != nil {
		return err
	}
	return writeManifest(appsDir, BetaPackageID, 5, 1)
}

func writeCollection(dir, name string, docs []bson.D) error {
	var buf bytes.Buffer
	for _, doc := range docs {
		raw, err := bson.Marshal(doc)
		if err != nil {
			return err
		}
		var lenBuf [4]byte
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(raw)))
		buf.Write(lenBuf[:])
		buf.Write(raw)
	}
	return os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644)
}

func writeManifest(appsDir, pkgID string, appVersion, minUpgradable uint32) error {
	_, seg := capnp.NewSingleSegmentMessage(nil)
	manifest, err := spk.NewRootManifest(seg)
	if err != nil {
		return err
	}
	manifest.SetAppVersion(appVersion)
	manifest.SetMinUpgradableAppVersion(minUpgradable)
	var buf bytes.Buffer
	if err := capnp.NewEncoder(&buf).Encode(manifest.Segment().Message()); err != nil {
		return err
	}
	dir := filepath.Join(appsDir, pkgID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "sandstorm-manifest"), buf.Bytes(), 0o644)
}
