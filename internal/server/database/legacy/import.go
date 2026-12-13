package legacy

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"capnproto.org/go/capnp/v3"
	_ "github.com/mattn/go-sqlite3"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/bsontype"
	"zenhack.net/go/tempest/capnp/identity"
	spk "zenhack.net/go/tempest/capnp/package"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/config"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/tokenutil"
	"zenhack.net/go/util/exn"
)

type iter struct {
	r io.Reader
}

func (it iter) readValue() (bson.Raw, error) {
	var lenBuf [4]byte
	_, err := io.ReadFull(it.r, lenBuf[:])
	if err != nil {
		return nil, err
	}
	length := binary.LittleEndian.Uint32(lenBuf[:])
	ret := make([]byte, int(length))
	_, err = io.ReadFull(it.r, ret)
	return bson.Raw(ret), err
}

func Import(sqlitePath, snapshotDir string) error {
	return exn.Try0(func(throw exn.Thrower) {
		sqliteDB, err := sql.Open("sqlite3", sqlitePath)
		throw(err)
		db, err := database.InitDB(sqliteDB)
		throw(err)
		tx, err := db.Begin()
		throw(err)
		defer tx.Rollback()
		throw(importUsers(snapshotDir, tx))
		throw(importPackages(snapshotDir, tx))
		throw(importGrains(snapshotDir, tx))
		throw(importSignupKeys(snapshotDir, tx))
		throw(tx.Commit())
	})
}

func eachEntry(snapshotDir, collection string, tx database.Tx, fn func(bson.Raw)) error {
	return exn.Try0(func(throw exn.Thrower) {
		f, err := os.Open(filepath.Join(snapshotDir, collection))
		throw(err)
		defer f.Close()
		it := iter{r: f}
		for {
			raw, err := it.readValue()
			if err == io.EOF {
				return
			}
			throw(err)
			fn(raw)
		}
	})
}

type user struct {
	ID      string
	Type    string
	Role    types.Role
	Profile struct {
		DisplayName     string
		PreferredHandle string
		// Pronouns is Sandstorm's profile.pronoun string: "neutral",
		// "male", "female" or "robot".
		Pronouns string
	}

	Services struct {
		Dev struct {
			Name    string
			IsAdmin bool
		}
		Email struct {
			Email string
		}
		// Google and Github are Sandstorm's OAuth services. Their `id` is
		// the credential's scoped id: Google's stable subject (a string)
		// and GitHub's numeric user id (Meteor stores it as a number).
		Google struct {
			ID string
		}
		Github struct {
			ID string
		}
	}

	LoginCredentials    []string
	NonloginCredentials []string
}

// Decodes a list of credentials in the form of loginCredentials or nonloginCredentials.
func decodeCredentialList(e bson.RawElement) ([]string, error) {
	return exn.Try(func(throw exn.Thrower) []string {
		var ret []string
		vals, err := e.Value().Array().Values()
		throw(err)
		for _, v := range vals {
			elts, err := v.Document().Elements()
			throw(err)
			for _, e := range elts {
				if e.Key() == "id" {
					ret = append(ret, e.Value().StringValue())
				}
			}
		}
		return ret
	})
}

func decodeUser(raw bson.Raw) (user, error) {
	return exn.Try(func(throw exn.Thrower) (ret user) {
		elts, err := raw.Elements()
		throw(err)

		ret.Role = types.RoleVisitor

		for _, e := range elts {
			switch e.Key() {
			case "_id":
				ret.ID = e.Value().StringValue()
			case "type":
				ret.Type = e.Value().StringValue()
			case "isAdmin":
				ret.Role = types.RoleAdmin
			case "signupKey":
				// The presence of this key means the user is not a visitor.
				// isAdmin takes precedence though.
				if ret.Role == types.RoleVisitor {
					ret.Role = types.RoleUser
				}
			case "profile":
				pelts, err := e.Value().Document().Elements()
				throw(err)
				for _, pe := range pelts {
					switch pe.Key() {
					case "name":
						ret.Profile.DisplayName = pe.Value().StringValue()
					case "handle":
						ret.Profile.PreferredHandle = pe.Value().StringValue()
					case "pronoun":
						ret.Profile.Pronouns = pe.Value().StringValue()
					}
				}
			case "loginCredentials":
				ret.LoginCredentials, err = decodeCredentialList(e)
				throw(err)
			case "nonloginCredentials":
				ret.NonloginCredentials, err = decodeCredentialList(e)
				throw(err)
			case "services":
				selts, err := e.Value().Document().Elements()
				throw(err)
				for _, se := range selts {
					switch se.Key() {
					case "dev":
						delts, err := se.Value().Document().Elements()
						throw(err)
						for _, de := range delts {
							switch de.Key() {
							case "name":
								ret.Services.Dev.Name = de.Value().StringValue()
							case "isAdmin":
								ret.Services.Dev.IsAdmin = de.Value().Boolean()
							}
						}
					case "email":
						eelts, err := se.Value().Document().Elements()
						throw(err)
						for _, ee := range eelts {
							switch ee.Key() {
							case "email":
								ret.Services.Email.Email = ee.Value().StringValue()
							}
						}
					case "google":
						gelts, err := se.Value().Document().Elements()
						throw(err)
						for _, ge := range gelts {
							switch ge.Key() {
							case "id":
								ret.Services.Google.ID = bsonIDString(ge.Value())
							}
						}
					case "github":
						gelts, err := se.Value().Document().Elements()
						throw(err)
						for _, ge := range gelts {
							switch ge.Key() {
							case "id":
								ret.Services.Github.ID = bsonIDString(ge.Value())
							}
						}
					default:
						// Other Sandstorm services (ldap, saml, ...) stay
						// out of scope; see decision 5.
					}
				}
			}
		}
		return
	})
}

// bsonIDString reads a BSON value that Sandstorm stores as either text
// (Google's subject) or a number (GitHub's numeric id) as its string form.
// Anything else is empty, which the caller treats as "no credential".
func bsonIDString(v bson.RawValue) string {
	switch v.Type {
	case bsontype.String:
		return v.StringValue()
	case bsontype.Int32:
		return strconv.FormatInt(int64(v.Int32()), 10)
	case bsontype.Int64:
		return strconv.FormatInt(v.Int64(), 10)
	case bsontype.Double:
		return strconv.FormatInt(int64(v.Double()), 10)
	default:
		return ""
	}
}

type credentialOwner struct {
	accountID string
	login     bool
}

func importUsers(snapshotDir string, tx database.Tx) error {
	// Mapping from credential ids to info about their owner:
	credentialOwners := make(map[string]credentialOwner)

	return exn.Try0(func(throw exn.Thrower) {
		// We do this in two passes, accounts first, then credentials.
		throw(eachEntry(snapshotDir, "users", tx, func(raw bson.Raw) {
			u, err := decodeUser(raw)
			throw(err)

			if u.Type != "account" {
				return
			}
			_, seg := capnp.NewSingleSegmentMessage(nil)
			profile, err := identity.NewRootProfile(seg)
			throw(err)
			displayName, err := profile.NewDisplayName()
			throw(err)
			throw(displayName.SetDefaultText(u.Profile.DisplayName))
			throw(profile.SetPreferredHandle(u.Profile.PreferredHandle))
			// identity.capnp's enum has the same four names Sandstorm
			// stores; an unknown value falls back to neutral (the
			// schema's default) rather than failing the migration.
			profile.SetPronouns(identity.Profile_PronounsFromString(u.Profile.Pronouns))
			throw(tx.AddAccount(database.NewAccount{
				ID:      types.AccountID(u.ID),
				Role:    u.Role,
				Profile: profile,
			}))
			// Store these for lookup during the second pass:
			for _, credID := range u.LoginCredentials {
				credentialOwners[credID] = credentialOwner{
					accountID: u.ID,
					login:     true,
				}
			}
			for _, credID := range u.NonloginCredentials {
				credentialOwners[credID] = credentialOwner{
					accountID: u.ID,
					login:     false,
				}
			}
		}))
		throw(eachEntry(snapshotDir, "users", tx, func(raw bson.Raw) {
			u, err := decodeUser(raw)
			throw(err)

			if u.Type != "credential" {
				return
			}
			owner := credentialOwners[u.ID]
			var entry database.NewCredential
			entry.AccountID = types.AccountID(owner.accountID)
			entry.Login = owner.login
			if u.Services.Dev.Name != "" {
				entry.Credential = types.Credential{
					Type:     types.DevCredential,
					ScopedID: u.Services.Dev.Name,
				}
			} else if u.Services.Email.Email != "" {
				entry.Credential = types.Credential{
					Type:     types.EmailCredential,
					ScopedID: u.Services.Email.Email,
				}
			} else if u.Services.Google.ID != "" {
				// Google's subject survives the migration: Tempest's google
				// provider keys the credential by the same `sub`.
				entry.Credential = types.Credential{
					Type:     types.GoogleCredential,
					ScopedID: u.Services.Google.ID,
				}
			} else if u.Services.Github.ID != "" {
				// Sandstorm already used GitHub's numeric id; keep it, so a
				// migrated user's next GitHub login lands on this account.
				entry.Credential = types.Credential{
					Type:     types.GitHubCredential,
					ScopedID: u.Services.Github.ID,
				}
			} else {
				fmt.Println("TODO: add support for other credential types (skipping)")
				return
			}
			throw(tx.AddCredential(entry))
		}))
	})
}

// appsDir is where Sandstorm keeps installed packages, each in a directory
// named after its package id. It is a variable so Import's tests can point it
// at a temporary tree instead of the configured local state directory.
var appsDir = config.Localstatedir + "/sandstorm/apps"

func importPackages(snapshotDir string, tx database.Tx) error {
	return exn.Try0(func(throw exn.Thrower) {
		throw(eachEntry(snapshotDir, "packages", tx, func(raw bson.Raw) {
			elts, err := raw.Elements()
			throw(err)

			var pkg database.Package
			var installTime time.Time
			for _, e := range elts {
				switch e.Key() {
				case "_id":
					pkg.ID = types.ID[database.Package](e.Value().StringValue())
				case "appId":
					// Sandstorm stores the app id (the package signing
					// key) in the same base32 text form spk.AppID.String()
					// produces, so it can be compared with a freshly
					// installed package's appId directly.
					pkg.AppID = e.Value().StringValue()
				case "createdAt", "updatedAt":
					// Not present in all snapshots; the first one wins so
					// createdAt is preferred over updatedAt.
					if installTime.IsZero() && e.Value().Type == bson.TypeDateTime {
						installTime = time.UnixMilli(e.Value().DateTime())
					}
				}
			}

			path := filepath.Join(appsDir, string(pkg.ID), "sandstorm-manifest")
			buf, err := os.ReadFile(path)
			throw(err)
			msg, err := capnp.Unmarshal(buf)
			throw(err)
			manifest, err := spk.ReadRootManifest(msg)
			throw(err)
			pkg.Manifest = manifest
			pkg.InstallTime = installTime
			// Sandstorm packages are global, so there is no owner.
			throw(tx.AddPackage(pkg))
			throw(tx.ReadyPackage(pkg.ID))
		}))
	})
}

func importGrains(snapshotDir string, tx database.Tx) error {
	return exn.Try0(func(throw exn.Thrower) {
		throw(eachEntry(snapshotDir, "grains", tx, func(raw bson.Raw) {
			elts, err := raw.Elements()
			throw(err)

			var grain database.NewGrain

			for _, e := range elts {
				switch e.Key() {
				case "_id":
					grain.GrainID = types.GrainID(e.Value().StringValue())
				case "packageId":
					grain.PkgID = types.ID[database.Package](e.Value().StringValue())
				case "title":
					grain.Title = e.Value().StringValue()
				case "userId":
					grain.OwnerID = types.AccountID(e.Value().StringValue())
				}
			}

			throw(tx.AddGrain(grain))
		}))
	})
}

// signupKeyDoc is the subset of Sandstorm's signupKeys document that maps to
// an invites row. Sandstorm stores only a boolean `used` (no timestamp or
// redeemer), no expiry, and no creator on the key itself: the key's `_id` is
// the plaintext token, which is what lets unused Sandstorm invite URLs keep
// working after migration (sha256(token) matches).
type signupKeyDoc struct {
	ID      string
	Role    types.Role
	Note    string
	Email   string
	Created time.Time
	Used    bool
}

func decodeSignupKey(raw bson.Raw) (signupKeyDoc, error) {
	return exn.Try(func(throw exn.Thrower) (ret signupKeyDoc) {
		ret.Role = types.RoleUser
		isAdmin := false

		elts, err := raw.Elements()
		throw(err)
		for _, e := range elts {
			switch e.Key() {
			case "_id":
				ret.ID = e.Value().StringValue()
			case "role":
				role := types.Role(e.Value().StringValue())
				if role.IsValid() {
					ret.Role = role
				}
			case "isAdmin":
				isAdmin = e.Value().Boolean()
			case "note":
				ret.Note = e.Value().StringValue()
			case "email":
				ret.Email = e.Value().StringValue()
			case "created":
				// Not present in every snapshot; a missing timestamp
				// falls back to the import time.
				if e.Value().Type == bson.TypeDateTime {
					ret.Created = time.UnixMilli(e.Value().DateTime())
				}
			case "used":
				ret.Used = e.Value().Boolean()
			}
		}
		if isAdmin {
			ret.Role = types.RoleAdmin
		}
		return
	})
}

// importSignupKeys maps Sandstorm's signupKeys collection to invites. The
// role defaults to "user" because a Sandstorm signup key is exactly what
// distinguished a user from a visitor (see decodeUser's `signupKey` case).
// createdBy is the first imported admin, or NULL when the snapshot has no
// admin; used keys are marked with usedAt set and usedBy NULL because
// Sandstorm does not record who redeemed them.
func importSignupKeys(snapshotDir string, tx database.Tx) error {
	return exn.Try0(func(throw exn.Thrower) {
		path := filepath.Join(snapshotDir, "signupKeys")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			// Older exports may omit the collection.
			return
		}
		createdBy, _, err := tx.FirstAdminAccountID()
		throw(err)
		now := time.Now()
		throw(eachEntry(snapshotDir, "signupKeys", tx, func(raw bson.Raw) {
			key, err := decodeSignupKey(raw)
			throw(err)
			if key.ID == "" {
				return
			}
			createdAt := key.Created
			if createdAt.IsZero() {
				createdAt = now
			}
			var usedAt time.Time
			if key.Used {
				// A used key is unredeemable; the timestamp is the best
				// available approximation, not a recorded fact.
				usedAt = createdAt
			}
			throw(tx.CreateInvite(database.Invite{
				TokenHash: tokenutil.HashToken(key.ID),
				Role:      key.Role,
				Note:      key.Note,
				Email:     key.Email,
				CreatedBy: createdBy,
				CreatedAt: createdAt,
				UsedAt:    usedAt,
			}))
		}))
	})
}
