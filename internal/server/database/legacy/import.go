package legacy

import (
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3"
	_ "github.com/mattn/go-sqlite3" // registers the sqlite3 database/sql driver

	"go.mongodb.org/mongo-driver/bson"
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

// Summary reports what Import changed. It carries counts and warnings only:
// never credentials, invite tokens, or API token secrets (M7-05a R5).
type Summary struct {
	Accounts        int
	Admins          int
	Users           int
	Visitors        int
	Credentials     int
	CredentialTypes map[types.CredentialType]int
	Packages        int
	Grains          int
	Grants          int
	Invites         int
	APITokens       int
	Orgs            int
	OrgAdmins       int
	PublishedSites  int
	Warnings        []string
}

func (s *Summary) warn(format string, args ...any) {
	s.Warnings = append(s.Warnings, fmt.Sprintf(format, args...))
}

func (s *Summary) countCredential(t types.CredentialType) {
	s.Credentials++
	if s.CredentialTypes == nil {
		s.CredentialTypes = make(map[types.CredentialType]int)
	}
	s.CredentialTypes[t]++
}

// Options controls how Import runs (M7-05b).
type Options struct {
	// DryRun runs the whole import (including the verification pass) against
	// an in-memory database and never creates or writes the SQLite file at
	// sqlitePath. The returned Summary says what a real import would do.
	DryRun bool
}

// Import reads the Sandstorm MongoDB snapshot in snapshotDir into the SQLite
// database at sqlitePath. The target must be a fresh (or schema-only) database:
// importing into one that already holds rows is refused with an error wrapping
// database.ErrDatabaseNotEmpty (M7-05a R4). Import never starts containers.
//
// Import applies the schema migrations before writing any rows (M7-05b R3)
// and verifies the imported row counts against the snapshot before committing
// (M7-05b R1); a mismatch returns an error wrapping ErrVerificationMismatch and
// leaves no imported rows.
func Import(sqlitePath, snapshotDir string, opts Options) (Summary, error) {
	return importWithExpectation(sqlitePath, snapshotDir, opts, expectedCounts)
}

// importWithExpectation is Import with the snapshot-expectation pass passed in,
// so TestVerificationMismatchFailsImport can prove a mismatch aborts the import
// without a faulty importer.
func importWithExpectation(
	sqlitePath, snapshotDir string,
	opts Options,
	expectedFn func(snapshotDir string) (Summary, error),
) (Summary, error) {
	var summary Summary
	err := exn.Try0(func(throw exn.Thrower) {
		var (
			sqlDB  *sql.DB
			err    error
			commit = true
		)
		if opts.DryRun {
			// An in-memory database: a dry run never opens or creates the
			// target file (M7-05b Pitfalls). One connection, because each
			// pooled connection to ":memory:" is its own database.
			sqlDB, err = database.OpenSQL(":memory:")
			throw(err)
			sqlDB.SetMaxOpenConns(1)
			commit = false
		} else {
			sqlDB, err = database.OpenSQL(sqlitePath)
			throw(err)
		}
		defer func() { _ = sqlDB.Close() }()
		db, err := database.InitDB(sqlDB)
		throw(err)
		tx, err := db.Begin()
		throw(err)
		defer tx.Rollback()
		if err := tx.CheckImportTargetEmpty(); err != nil {
			throw(fmt.Errorf("refusing to import into %s: %w", sqlitePath, err))
		}
		throw(importUsers(snapshotDir, tx, &summary))
		throw(importOrgs(snapshotDir, tx, &summary))
		throw(importPackages(snapshotDir, tx, &summary))
		viewInfos, err := importGrains(snapshotDir, tx, &summary)
		throw(err)
		throw(importApiTokens(snapshotDir, tx, viewInfos, &summary))
		throw(importSignupKeys(snapshotDir, tx, &summary))

		// Verification pass (M7-05b R1): compare the snapshot's expected
		// counts with the rows actually inserted, so a silent drop fails the
		// import instead of looking like success.
		expected, err := expectedFn(snapshotDir)
		throw(err)
		actual, err := tx.ImportCounts()
		throw(err)
		throw(verifyCounts(expected, summaryFromRowCounts(actual)))

		if commit {
			throw(tx.Commit())
		}
	})
	if err != nil {
		return Summary{}, err
	}
	return summary, nil
}

// summaryFromRowCounts adapts the database row counts read back inside the
// import transaction to the shape the verification pass compares against.
func summaryFromRowCounts(c database.ImportCounts) Summary {
	return Summary{
		Accounts:        c.Accounts,
		Admins:          c.Admins,
		Users:           c.Users,
		Visitors:        c.Visitors,
		Credentials:     c.Credentials,
		CredentialTypes: c.CredentialTypes,
		Packages:        c.Packages,
		Grains:          c.Grains,
		Grants:          c.Grants,
		Invites:         c.Invites,
		APITokens:       c.APITokens,
		Orgs:            c.Orgs,
		OrgAdmins:       c.OrgAdmins,
		PublishedSites:  c.PublishedSites,
	}
}

func eachEntry(snapshotDir, collection string, tx database.Tx, fn func(bson.Raw)) error {
	return exn.Try0(func(throw exn.Thrower) {
		f, err := os.Open(filepath.Join(snapshotDir, collection))
		throw(err)
		defer func() { _ = f.Close() }()
		it := iter{r: f}
		for {
			raw, err := it.readValue()
			if errors.Is(err, io.EOF) {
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
		// LDAP is Sandstorm's LDAP service. Its `id` is the credential's
		// scoped id, the user's directory DN (M17-02).
		LDAP struct {
			ID string
		}
		// SAML is Sandstorm's SAML service. Its `id` is the assertion
		// NameID (M17-03); Tempest stores it as the legacy bare scoped id,
		// which the provider accepts as a fallback for migrated accounts.
		SAML struct {
			ID string
		}
	}

	LoginCredentials    []string
	NonloginCredentials []string

	// UnknownServices names services.<name> entries that no Tempest login
	// provider maps (password, ...). Report them rather than silently
	// dropping the credential (M7-05a R6).
	UnknownServices []string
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
					case "ldap":
						lelts, err := se.Value().Document().Elements()
						throw(err)
						for _, le := range lelts {
							switch le.Key() {
							case "id":
								ret.Services.LDAP.ID = bsonIDString(le.Value())
							}
						}
					case "saml":
						selts, err := se.Value().Document().Elements()
						throw(err)
						for _, sel := range selts {
							switch sel.Key() {
							case "id":
								ret.Services.SAML.ID = bsonIDString(sel.Value())
							}
						}
					default:
						// Other Sandstorm services (password, ...) stay out
						// of scope; record the name so importUsers can report
						// the skipped credential.
						ret.UnknownServices = append(ret.UnknownServices, se.Key())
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
	case bson.TypeString:
		return v.StringValue()
	case bson.TypeInt32:
		return strconv.FormatInt(int64(v.Int32()), 10)
	case bson.TypeInt64:
		return strconv.FormatInt(v.Int64(), 10)
	case bson.TypeDouble:
		return strconv.FormatInt(int64(v.Double()), 10)
	default:
		return ""
	}
}

type credentialOwner struct {
	accountID string
	login     bool
}

func importUsers(snapshotDir string, tx database.Tx, summary *Summary) error {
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
			// M4-06b's accounts.emailNotifications is not imported: a
			// Sandstorm export records no per-user email-notification
			// preference, so every migrated account keeps the column
			// default (1 = on) and can opt out afterwards.
			throw(tx.AddAccount(database.NewAccount{
				ID:      types.AccountID(u.ID),
				Role:    u.Role,
				Profile: profile,
			}))
			summary.Accounts++
			switch u.Role {
			case types.RoleAdmin:
				summary.Admins++
			case types.RoleUser:
				summary.Users++
			default:
				summary.Visitors++
			}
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
			} else if u.Services.LDAP.ID != "" {
				// M17-02: Sandstorm's LDAP credential carries the user's
				// directory DN as `id`; Tempest's LDAP provider keys the
				// credential by the same DN, so the next bind lands on this
				// account. No password (or email address) is imported.
				entry.Credential = types.Credential{
					Type:     types.LDAPCredential,
					ScopedID: u.Services.LDAP.ID,
				}
			} else if u.Services.SAML.ID != "" {
				// M17-03: Sandstorm's SAML credential carries the assertion
				// NameID as `id`. Import it as the legacy bare scoped id;
				// the provider's issuer-scoped login falls back to it so a
				// migrated SAML account still lands on the same account.
				entry.Credential = types.Credential{
					Type:     types.SAMLCredential,
					ScopedID: u.Services.SAML.ID,
				}
			} else {
				if len(u.UnknownServices) > 0 {
					for _, svc := range u.UnknownServices {
						summary.warn("credential service %q is not supported and was skipped", svc)
					}
				} else {
					summary.warn("a credential has no supported service and was skipped")
				}
				return
			}
			throw(tx.AddCredential(entry))
			summary.countCredential(entry.Credential.Type)
		}))
	})
}

// organizationDoc is the subset of Sandstorm's optional `organization`
// collection (present in Oasis-style exports; self-hosted snapshots do not
// have it) that Tempest maps to an orgs row.
type organizationDoc struct {
	ID                           string
	Name                         string
	Domain                       string
	DisallowOutsideCollaboration bool
	TOSURL                       string
	PrivacyURL                   string
}

func decodeOrganization(raw bson.Raw) (organizationDoc, error) {
	return exn.Try(func(throw exn.Thrower) (ret organizationDoc) {
		elts, err := raw.Elements()
		throw(err)
		for _, e := range elts {
			switch e.Key() {
			case "_id":
				ret.ID = bsonIDString(e.Value())
			case "name":
				ret.Name = e.Value().StringValue()
			// Sandstorm's settings documents call it emailDomain; an
			// organization document uses domain. Accept either.
			case "domain", "emailDomain":
				if ret.Domain == "" {
					ret.Domain = e.Value().StringValue()
				}
			case "disallowOutsideCollaboration", "disallowCollaboration":
				if e.Value().Type == bson.TypeBoolean {
					ret.DisallowOutsideCollaboration = e.Value().Boolean()
				}
			case "tosUrl", "termsOfServiceUrl":
				ret.TOSURL = e.Value().StringValue()
			case "privacyUrl", "privacyPolicyUrl":
				ret.PrivacyURL = e.Value().StringValue()
			}
		}
		return ret
	})
}

// importOrgs maps Sandstorm's optional organization document. Membership is
// deliberately not imported: it is derived from verified email domains, and
// the startup backfill (M3-08 R2) recreates it from the imported email
// credentials. Organization admins (M17-25) are not imported either: Sandstorm
// has no org-scoped admin role in this export, so imported organizations
// start with no orgAdmins rows and remain server-admin-only. Branding assets
// live in Sandstorm's StaticAssets/GridFS and stay an accepted gap.
func importOrgs(snapshotDir string, tx database.Tx, summary *Summary) error {
	return exn.Try0(func(throw exn.Thrower) {
		if _, err := os.Stat(filepath.Join(snapshotDir, "organization")); err != nil {
			if os.IsNotExist(err) {
				return
			}
			throw(err)
		}
		throw(eachEntry(snapshotDir, "organization", tx, func(raw bson.Raw) {
			doc, err := decodeOrganization(raw)
			throw(err)
			domain := strings.ToLower(strings.TrimSpace(doc.Domain))
			if doc.ID == "" || doc.Name == "" || !strings.Contains(domain, ".") ||
				strings.ContainsAny(domain, " @") {
				// An organization is optional and a partial row would
				// misidentify a domain, so skip what cannot be mapped.
				return
			}
			err = tx.CreateOrg(database.Org{
				ID:                           doc.ID,
				Name:                         doc.Name,
				Domain:                       domain,
				TOSURL:                       doc.TOSURL,
				PrivacyURL:                   doc.PrivacyURL,
				DisallowOutsideCollaboration: doc.DisallowOutsideCollaboration,
			})
			if errors.Is(err, database.ErrOrgDomainTaken) {
				// One domain identifies one org; a duplicate document is
				// ignored rather than failing the whole import.
				return
			}
			throw(err)
			summary.Orgs++
		}))
	})
}

// appsDir is where Sandstorm keeps installed packages, each in a directory
// named after its package id. It is a variable so Import's tests can point it
// at a temporary tree; empty means "read config.Localstatedir at call time".
var appsDir string

// packagesRoot returns the package directory, honoring an injected appsDir
// (tests) and otherwise reading config.Localstatedir at call time so
// config.SetLocalstatedir applies.
func packagesRoot() string {
	if appsDir != "" {
		return appsDir
	}
	return filepath.Join(config.Localstatedir, "sandstorm", "apps")
}

func importPackages(snapshotDir string, tx database.Tx, summary *Summary) error {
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

			path := filepath.Join(packagesRoot(), string(pkg.ID), "sandstorm-manifest")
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
			summary.Packages++
			if pkg.AppID == "" {
				// Old exports may omit appId. It is a signing-key hash, so
				// the importer cannot fabricate one (M7-05a Pitfalls).
				summary.warn("package %s has no appId in the snapshot; it will not match future updates", pkg.ID)
			}
		}))
	})
}

// decodedGrainViewInfo is the part of Sandstorm's cachedViewInfo JSON needed to
// resolve a share's permissions at import time: how many permissions the app
// declares and each role's permission bits.
type decodedGrainViewInfo struct {
	permCount int
	rolePerms [][]bool
}

// legacyGrainShare is one entry of an old grain document's `users` array.
type legacyGrainShare struct {
	Grantee     types.AccountID
	Permissions []bool
}

// grainDoc is the subset of a Sandstorm grain document the importer maps.
// importGrains and the verification pass's expectedCounts both decode through
// this, so the importer and the expectation cannot read one document
// differently (M7-05b R1).
type grainDoc struct {
	Grain        database.NewGrain
	PublicID     string
	Shares       []legacyGrainShare
	ViewInfo     decodedGrainViewInfo
	HaveViewInfo bool
}

func decodeGrainDoc(raw bson.Raw) (grainDoc, error) {
	return exn.Try(func(throw exn.Thrower) (ret grainDoc) {
		elts, err := raw.Elements()
		throw(err)
		for _, e := range elts {
			switch e.Key() {
			case "_id":
				ret.Grain.GrainID = types.GrainID(e.Value().StringValue())
			case "packageId":
				ret.Grain.PkgID = types.ID[database.Package](e.Value().StringValue())
			case "title":
				ret.Grain.Title = e.Value().StringValue()
			case "userId":
				ret.Grain.OwnerID = types.AccountID(e.Value().StringValue())
			case "publicId":
				ret.PublicID = e.Value().StringValue()
			case "cachedViewInfo":
				if vi, ok := decodeCachedViewInfo(e.Value()); ok {
					ret.ViewInfo = vi
					ret.HaveViewInfo = true
				}
			case "users":
				ret.Shares = decodeLegacyGrainShares(e.Value())
			}
		}
		return
	})
}

// importGrains imports the grains, their legacy `users` shares (best effort),
// and returns each grain's cachedViewInfo dimensions so importApiTokens can
// resolve role-based grants. Sandstorm's real sharing lives in apiTokens; the
// `users` array exists only in some older exports and is mapped when present.
//
// Legacy import parity (M6-05a): Sandstorm has no per-grain cgroup limit
// concept, so grains.memoryMax and grains.cpuMax have no source to map and
// are left NULL. Imported grains therefore use the Tempest server-wide
// MEMORY_MAX / CPU_MAX defaults until an admin sets an override on
// /admin/grains. Covered by TestImportGrainLimitsDefault.
//
// Legacy import parity (M6-05b): Sandstorm has no per-grain disk quota, so
// grains.diskQuota is left NULL (the DISK_QUOTA_BYTES server default applies),
// grains.diskUsed/diskOverQuota start at 0 and are filled by the first size
// check, and grains.projectId stays NULL until the disk-quota pass assigns
// one (project quotas are optional and filesystem-dependent). Covered by
// TestImportGrainDiskQuotaDefault.
//
// Legacy import parity (M17-10): Sandstorm has no per-grain standby timeout
// or disable setting, so grains.standbyTimeout and grains.standbyDisabled are
// left NULL. Imported grains therefore use the server-wide
// GRAIN_STANDBY_TIMEOUT / GRAIN_STANDBY_ENABLED defaults. Covered by
// TestImportGrainStandbyDefault.
func importGrains(snapshotDir string, tx database.Tx, summary *Summary) (map[types.GrainID]decodedGrainViewInfo, error) {
	viewInfos := make(map[types.GrainID]decodedGrainViewInfo)
	err := exn.Try0(func(throw exn.Thrower) {
		throw(eachEntry(snapshotDir, "grains", tx, func(raw bson.Raw) {
			doc, err := decodeGrainDoc(raw)
			throw(err)
			grain := doc.Grain

			// Legacy import parity (M17-17): Sandstorm exports no per-view
			// keyring rows; its shares land in grants and its saved
			// capabilities are opaque sturdy refs. AddGrain therefore creates
			// only the owner's root view row (with the per-view columns filled)
			// and no non-root views are imported. Covered by
			// TestImportedKeyringRowsMapOrRecordNoMapping.
			throw(tx.AddGrain(grain))
			summary.Grains++
			if doc.HaveViewInfo {
				viewInfos[grain.GrainID] = doc.ViewInfo
			}

			// M6-02: Sandstorm stores a grain's public id at grains.publicId
			// and serves /var/www at that id as soon as it exists, so an
			// imported site is published with scripts allowed (Sandstorm
			// puts no CSP on static publishing; Tempest's CSP scripts
			// setting is preserved).
			if doc.PublicID != "" && grain.OwnerID != "" {
				throw(tx.ImportPublishedSite(database.PublishedSite{
					PublicID:     doc.PublicID,
					GrainID:      grain.GrainID,
					AccountID:    grain.OwnerID,
					Path:         "",
					CreatedAt:    time.Now(),
					Published:    true,
					AllowScripts: true,
				}))
				summary.PublishedSites++
			}

			// Old exports carried the sharees on the grain document itself.
			// Map each to a grant from the owner, skipping ids the import did
			// not create (a grant must not point at a nonexistent account).
			// Every skip names the grain in a warning (M7-05b R1).
			for _, share := range doc.Shares {
				if share.Grantee == "" {
					summary.warn("skipped a legacy share on grain %s: the entry names no account", grain.GrainID)
					continue
				}
				if share.Grantee == grain.OwnerID {
					summary.warn("skipped a legacy share on grain %s: grantee %s is the owner", grain.GrainID, share.Grantee)
					continue
				}
				if _, err := tx.AccountByID(share.Grantee); err != nil {
					summary.warn("skipped a legacy share on grain %s: account %s was not imported", grain.GrainID, share.Grantee)
					continue
				}
				if _, err := tx.AccountByID(grain.OwnerID); err != nil {
					summary.warn("skipped a legacy share on grain %s: owner account %s was not imported", grain.GrainID, grain.OwnerID)
					continue
				}
				throw(tx.AddGrant(database.Grant{
					GrainID:     grain.GrainID,
					GranteeID:   share.Grantee,
					GrantorID:   grain.OwnerID,
					Permissions: share.Permissions,
					CreatedAt:   time.Now(),
				}))
				summary.Grants++
			}
		}))
	})
	return viewInfos, err
}

// decodeCachedViewInfo reads the app's permission width and role bits out of
// Sandstorm's cachedViewInfo object. capnp JSON encodes a BitList as an array
// of booleans and a struct list as an array of objects.
func decodeCachedViewInfo(v bson.RawValue) (decodedGrainViewInfo, bool) {
	var vi decodedGrainViewInfo
	if v.Type != bson.TypeEmbeddedDocument {
		return vi, false
	}
	doc := v.Document()
	if p, err := doc.LookupErr("permissions"); err == nil && p.Type == bson.TypeArray {
		if vals, err := p.Array().Values(); err == nil {
			vi.permCount = len(vals)
		}
	}
	if r, err := doc.LookupErr("roles"); err == nil && r.Type == bson.TypeArray {
		if vals, err := r.Array().Values(); err == nil {
			for _, rv := range vals {
				var perms []bool
				if rv.Type == bson.TypeEmbeddedDocument {
					perms, _ = decodePermissionField(rv.Document(), "permissions")
				}
				vi.rolePerms = append(vi.rolePerms, perms)
			}
		}
	}
	return vi, vi.permCount > 0 || len(vi.rolePerms) > 0
}

// decodeLegacyGrainShares reads an old grain document's `users` array. Each
// entry names an account (accountId in newer exports, userId in older ones)
// and, when this mapping is possible at all, a permission set.
func decodeLegacyGrainShares(v bson.RawValue) []legacyGrainShare {
	if v.Type != bson.TypeArray {
		return nil
	}
	vals, err := v.Array().Values()
	if err != nil {
		return nil
	}
	var ret []legacyGrainShare
	for _, uv := range vals {
		if uv.Type != bson.TypeEmbeddedDocument {
			continue
		}
		doc := uv.Document()
		var share legacyGrainShare
		if a, err := doc.LookupErr("accountId"); err == nil && a.Type == bson.TypeString {
			share.Grantee = types.AccountID(a.StringValue())
		} else if a, err := doc.LookupErr("userId"); err == nil && a.Type == bson.TypeString {
			share.Grantee = types.AccountID(a.StringValue())
		}
		perms, ok := decodePermissionField(doc, "permissions")
		if share.Grantee == "" || !ok {
			// A role name without the app's role table cannot be resolved at
			// import time; skip rather than guess a permission set.
			continue
		}
		share.Permissions = perms
		ret = append(ret, share)
	}
	return ret
}

// decodePermissionField decodes a permissions field from a BSON document.
func decodePermissionField(doc bson.Raw, key string) ([]bool, bool) {
	v, err := doc.LookupErr(key)
	if err != nil {
		return nil, false
	}
	return decodePermissionValue(v)
}

// decodePermissionValue reads a permission set stored either as a 't'/'f'
// string or as an array of booleans.
func decodePermissionValue(v bson.RawValue) ([]bool, bool) {
	switch v.Type {
	case bson.TypeString:
		s := v.StringValue()
		perms := make([]bool, len(s))
		for i := range s {
			switch s[i] {
			case 't':
				perms[i] = true
			case 'f':
			default:
				return nil, false
			}
		}
		return perms, true
	case bson.TypeArray:
		vals, err := v.Array().Values()
		if err != nil {
			return nil, false
		}
		perms := make([]bool, len(vals))
		for i, x := range vals {
			perms[i] = x.Boolean()
		}
		return perms, true
	}
	return nil, false
}

// roleAssignment mirrors the subset of Grain.ViewSharingLink.RoleAssignment
// that Sandstorm stores on an apiToken.
type roleAssignment struct {
	mode   string // "", "none", "allAccess" or "roleId"
	roleID int
	add    []bool
	remove []bool
}

// decodeRoleAssignment reads a roleAssignment. Meteor stores it as an embedded
// document ({allAccess: null}, {roleId: 1}, ...); some exports stringify it.
func decodeRoleAssignment(v bson.RawValue) (roleAssignment, bool) {
	var ra roleAssignment
	switch v.Type {
	case bson.TypeEmbeddedDocument:
		elts, err := v.Document().Elements()
		if err != nil {
			return ra, false
		}
		for _, e := range elts {
			switch e.Key() {
			case "allAccess":
				ra.mode = "allAccess"
			case "none":
				ra.mode = "none"
			case "roleId":
				ra.mode = "roleId"
				switch e.Value().Type {
				case bson.TypeInt32:
					ra.roleID = int(e.Value().Int32())
				case bson.TypeInt64:
					ra.roleID = int(e.Value().Int64())
				}
			case "addPermissions":
				ra.add, _ = decodePermissionValue(e.Value())
			case "removePermissions":
				ra.remove, _ = decodePermissionValue(e.Value())
			}
		}
		return ra, true
	case bson.TypeString:
		var j struct {
			AllAccess         *struct{} `json:"allAccess"`
			None              *struct{} `json:"none"`
			RoleID            *int      `json:"roleId"`
			AddPermissions    []bool    `json:"addPermissions"`
			RemovePermissions []bool    `json:"removePermissions"`
		}
		if err := json.Unmarshal([]byte(v.StringValue()), &j); err != nil {
			return ra, false
		}
		switch {
		case j.AllAccess != nil:
			ra.mode = "allAccess"
		case j.None != nil:
			ra.mode = "none"
		case j.RoleID != nil:
			ra.mode = "roleId"
			ra.roleID = *j.RoleID
		}
		ra.add = j.AddPermissions
		ra.remove = j.RemovePermissions
		return ra, true
	}
	return ra, false
}

// permissions resolves the role assignment against the app's view info. It
// fails when "all access" is requested but the app's permission width is
// unknown (a grain never opened before export), since an empty set would mean
// "no permissions" rather than "all".
func (ra roleAssignment) permissions(vi decodedGrainViewInfo) ([]bool, bool) {
	n := vi.permCount
	perms := make([]bool, n)
	switch ra.mode {
	case "allAccess", "":
		if n == 0 {
			return nil, false
		}
		for i := range perms {
			perms[i] = true
		}
	case "none":
		// All false.
	case "roleId":
		if ra.roleID < 0 || ra.roleID >= len(vi.rolePerms) {
			return nil, false
		}
		copy(perms, vi.rolePerms[ra.roleID])
	default:
		return nil, false
	}
	if len(ra.add) > len(perms) {
		perms = append(perms, make([]bool, len(ra.add)-len(perms))...)
	}
	for i, b := range ra.add {
		if b {
			perms[i] = true
		}
	}
	for i, b := range ra.remove {
		if b && i < len(perms) {
			perms[i] = false
		}
	}
	return perms, true
}

// decodeOwnerAccountID reads owner.user.accountId from an apiToken document;
// tokens owned by "the web" (webkey) or a grain have no named grantee.
func decodeOwnerAccountID(v bson.RawValue) string {
	if v.Type != bson.TypeEmbeddedDocument {
		return ""
	}
	user, err := v.Document().LookupErr("user")
	if err != nil || user.Type != bson.TypeEmbeddedDocument {
		return ""
	}
	acc, err := user.Document().LookupErr("accountId")
	if err != nil || acc.Type != bson.TypeString {
		return ""
	}
	return acc.StringValue()
}

// hasWebkeyOwner reports whether an apiToken's owner document is the webkey
// variant ({"webkey": {...}} or {"webkey": null}), the shape of a token not
// tied to a named user or a grain.
func hasWebkeyOwner(v bson.RawValue) bool {
	if v.Type != bson.TypeEmbeddedDocument {
		return false
	}
	elts, err := v.Document().Elements()
	if err != nil {
		return false
	}
	for _, e := range elts {
		if e.Key() == "webkey" {
			return true
		}
	}
	return false
}

// apiTokenDoc is the subset of a Sandstorm apiTokens document the importer
// maps. decodeAPITokenDoc only classifies the document's own fields;
// resolution against imported rows (grain owner, accounts, permissions) stays
// with the caller, because the verification pass's expectedCounts has no
// database to resolve against (M7-05b R1).
type apiTokenDoc struct {
	DocID      string
	GrainID    types.GrainID
	Grantee    types.AccountID // owner.user.accountId for a named share
	Grantor    types.AccountID // accountId of the token's creator
	Note       string
	Role       roleAssignment
	Created    time.Time
	ExpiresAt  time.Time
	IsWebkey   bool
	IsSharing  bool
	Skip       bool // saved capability, revoked, suspended, trashed or expired
	SkipReason string
}

func decodeAPITokenDoc(raw bson.Raw, now time.Time) (apiTokenDoc, error) {
	return exn.Try(func(throw exn.Thrower) (ret apiTokenDoc) {
		ret.Created = now
		elts, err := raw.Elements()
		throw(err)
		for _, e := range elts {
			switch e.Key() {
			case "_id":
				ret.DocID = e.Value().StringValue()
			case "grainId":
				ret.GrainID = types.GrainID(e.Value().StringValue())
			case "accountId":
				ret.Grantor = types.AccountID(e.Value().StringValue())
			case "petname":
				ret.Note = e.Value().StringValue()
			case "objectId":
				// A capability the app saved, not a UiView share.
				ret.Skip, ret.SkipReason = true, "saved capability"
			case "forSharing":
				if e.Value().Boolean() {
					ret.IsSharing = true
				}
			case "revoked":
				if e.Value().Boolean() {
					ret.Skip, ret.SkipReason = true, "revoked"
				}
			case "suspended":
				if e.Value().Boolean() {
					ret.Skip, ret.SkipReason = true, "suspended"
				}
			case "trashed":
				ret.Skip, ret.SkipReason = true, "trashed"
			case "expires":
				if e.Value().Type == bson.TypeDateTime {
					ret.ExpiresAt = time.UnixMilli(e.Value().DateTime())
					if ret.ExpiresAt.Before(now) {
						ret.Skip, ret.SkipReason = true, "expired"
					}
				}
			case "created":
				if e.Value().Type == bson.TypeDateTime {
					ret.Created = time.UnixMilli(e.Value().DateTime())
				}
			case "owner":
				ret.IsWebkey = hasWebkeyOwner(e.Value())
				ret.Grantee = types.AccountID(decodeOwnerAccountID(e.Value()))
			case "roleAssignment":
				if r, ok := decodeRoleAssignment(e.Value()); ok {
					ret.Role = r
				}
			}
		}
		return
	})
}

// importApiTokens maps Sandstorm's apiTokens collection to named grants and
// to Tempest API tokens (M6-03a). A token shared with a named user
// (owner.user.accountId) becomes one grants row; a webkey-owned token that
// is not a share link (owner.webkey, forSharing false) becomes an apiTokens
// row keyed by the raw sha256 decoded from Sandstorm's base64 `_id`, with
// the creator from `accountId`, petname as label, permissions resolved from
// roleAssignment, and delivery "bearer" (Sandstorm's host#token fragment form
// is not a Tempest route). Webkey share links (forSharing true) remain the
// accepted parity gap, and non-UiView tokens (objectId set) are not shares.
//
// This is the real sharing table in modern Sandstorm (the grains `users`
// array only exists in older exports). Permissions come from roleAssignment,
// resolved against the grain's cached ViewInfo; a share or token whose
// permissions cannot be resolved is skipped with a note rather than guessed.
// Every skip produces a warning naming the grain (M7-05b R1).
func importApiTokens(
	snapshotDir string,
	tx database.Tx,
	viewInfos map[types.GrainID]decodedGrainViewInfo,
	summary *Summary,
) error {
	return exn.Try0(func(throw exn.Thrower) {
		path := filepath.Join(snapshotDir, "apiTokens")
		if _, err := os.Stat(path); os.IsNotExist(err) {
			// Older exports may omit the collection.
			return
		}
		now := time.Now()
		throw(eachEntry(snapshotDir, "apiTokens", tx, func(raw bson.Raw) {
			doc, err := decodeAPITokenDoc(raw, now)
			throw(err)

			if doc.IsWebkey {
				if doc.Skip {
					summary.warn("skipped an API token on grain %s: %s", doc.GrainID, doc.SkipReason)
					return
				}
				if doc.GrainID == "" {
					summary.warn("skipped an API token: the token names no grain")
					return
				}
				if doc.IsSharing {
					summary.warn("skipped a Sandstorm sharing link on grain %s: share links are not imported", doc.GrainID)
					return
				}
				// Sandstorm's _id is base64(sha256(token)); Tempest stores the
				// raw digest, so a client holding the old token still matches.
				hash, err := base64.StdEncoding.DecodeString(doc.DocID)
				if err != nil || len(hash) != 32 {
					summary.warn("skipped an API token on grain %s: the token id is not a sha256", doc.GrainID)
					return
				}
				creator := doc.Grantor
				if creator == "" {
					summary.warn("skipped an API token on grain %s: the token names no creator", doc.GrainID)
					return
				}
				if _, err := tx.GrainOwner(doc.GrainID); err != nil {
					summary.warn("skipped an API token on grain %s: the grain was not imported", doc.GrainID)
					return
				}
				if _, err := tx.AccountByID(creator); err != nil {
					summary.warn("skipped an API token on grain %s: creator %s was not imported", doc.GrainID, creator)
					return
				}
				perms, ok := doc.Role.permissions(viewInfos[doc.GrainID])
				if !ok {
					summary.warn(
						"skipped an API token on grain %s: permissions cannot be resolved without cachedViewInfo",
						doc.GrainID,
					)
					return
				}
				label := doc.Note
				if label == "" {
					label = "Imported Sandstorm API token"
				}
				tok := database.APIToken{
					TokenHash:   hash,
					AccountID:   creator,
					GrainID:     doc.GrainID,
					Label:       label,
					Permissions: perms,
					Delivery:    database.APITokenDeliveryBearer,
					CreatedAt:   doc.Created,
				}
				if !doc.ExpiresAt.IsZero() {
					exp := doc.ExpiresAt
					tok.ExpiresAt = &exp
				}
				// A duplicate hash cannot occur in Sandstorm's collection
				// (_id is its primary key), so a conflict means a malformed
				// snapshot; failing loudly is better than silently dropping.
				throw(tx.AddAPIToken(tok))
				summary.APITokens++
				return
			}

			if doc.Skip {
				summary.warn("skipped a share on grain %s: %s", doc.GrainID, doc.SkipReason)
				return
			}
			if doc.GrainID == "" {
				summary.warn("skipped an apiTokens entry: it names no grain")
				return
			}
			if doc.Grantee == "" {
				summary.warn("skipped an apiTokens entry on grain %s: it is neither a named share nor a webkey token", doc.GrainID)
				return
			}
			owner, err := tx.GrainOwner(doc.GrainID)
			if err != nil {
				summary.warn("skipped a share on grain %s: the grain was not imported", doc.GrainID)
				return
			}
			if doc.Grantee == owner {
				summary.warn("skipped a share on grain %s: grantee %s is the owner", doc.GrainID, doc.Grantee)
				return
			}
			grantor := doc.Grantor
			if grantor == "" {
				grantor = owner
			}
			if _, err := tx.AccountByID(doc.Grantee); err != nil {
				summary.warn("skipped a share on grain %s: account %s was not imported", doc.GrainID, doc.Grantee)
				return
			}
			if _, err := tx.AccountByID(grantor); err != nil {
				summary.warn("skipped a share on grain %s: grantor %s was not imported", doc.GrainID, grantor)
				return
			}
			perms, ok := doc.Role.permissions(viewInfos[doc.GrainID])
			if !ok {
				summary.warn(
					"skipped a share on grain %s: permissions cannot be resolved without cachedViewInfo",
					doc.GrainID,
				)
				return
			}
			throw(tx.AddGrant(database.Grant{
				GrainID:     doc.GrainID,
				GranteeID:   doc.Grantee,
				GrantorID:   grantor,
				Permissions: perms,
				Note:        doc.Note,
				CreatedAt:   doc.Created,
			}))
			summary.Grants++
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
func importSignupKeys(snapshotDir string, tx database.Tx, summary *Summary) error {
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
			summary.Invites++
		}))
	})
}
