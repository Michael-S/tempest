package legacy

// The verification pass and summary formatting for the legacy importer
// (M7-05b). Import computes what a faithful import of the snapshot must
// produce by reading the snapshot collections directly (expectedCounts) and
// compares it with the rows actually inserted (verifyCounts). A mismatch is an
// error, not a warning: it means the importer dropped something silently.

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/util/exn"
)

// ErrVerificationMismatch is returned when the rows an import inserted do not
// match the counts derived from the snapshot (M7-05b R1).
var ErrVerificationMismatch = errors.New("import verification failed")

// Format renders a human-readable summary of an import: counts and warnings
// only, never credential material, invite tokens or other secrets (M7-05b
// R6). dryRun adds the closing "no changes written" line.
func (s Summary) Format(dryRun bool) string {
	var b strings.Builder
	parts := []string{
		fmt.Sprintf("%d %s", s.Admins, plural(s.Admins, "admin", "admins")),
		fmt.Sprintf("%d %s", s.Users, plural(s.Users, "user", "users")),
	}
	if s.Visitors > 0 {
		parts = append(parts, fmt.Sprintf("%d %s", s.Visitors, plural(s.Visitors, "visitor", "visitors")))
	}
	fmt.Fprintf(&b, "users: %d (%s)\n", s.Accounts, strings.Join(parts, ", "))

	names := make([]string, 0, len(s.CredentialTypes))
	for t := range s.CredentialTypes {
		names = append(names, string(t))
	}
	sort.Strings(names)
	fmt.Fprintf(&b, "credentials: %d", s.Credentials)
	if len(names) > 0 {
		byType := make([]string, 0, len(names))
		for _, name := range names {
			byType = append(byType, fmt.Sprintf("%s %d", name, s.CredentialTypes[types.CredentialType(name)]))
		}
		fmt.Fprintf(&b, " (%s)", strings.Join(byType, ", "))
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "packages: %d\n", s.Packages)
	fmt.Fprintf(&b, "grains: %d (grants: %d)\n", s.Grains, s.Grants)
	fmt.Fprintf(&b, "invites: %d\n", s.Invites)
	fmt.Fprintf(&b, "apiTokens: %d\n", s.APITokens)
	fmt.Fprintf(&b, "orgs: %d\n", s.Orgs)
	fmt.Fprintf(&b, "publishedSites: %d\n", s.PublishedSites)
	fmt.Fprintf(&b, "warnings: %d\n", len(s.Warnings))
	for _, w := range s.Warnings {
		fmt.Fprintf(&b, "  - %s\n", w)
	}
	if dryRun {
		b.WriteString("dry-run: no changes written\n")
	}
	return b.String()
}

func plural(n int, singular, pluralForm string) string {
	if n == 1 {
		return singular
	}
	return pluralForm
}

// verifyCounts compares the counts an import is expected to produce with the
// rows actually inserted. It reports every mismatching count, so one failure
// shows all the silent drops rather than only the first.
func verifyCounts(expected, actual Summary) error {
	var mismatches []string
	check := func(name string, want, got int) {
		if want != got {
			mismatches = append(mismatches, fmt.Sprintf("%s: expected %d, imported %d", name, want, got))
		}
	}
	check("accounts", expected.Accounts, actual.Accounts)
	check("admins", expected.Admins, actual.Admins)
	check("users", expected.Users, actual.Users)
	check("visitors", expected.Visitors, actual.Visitors)
	check("credentials", expected.Credentials, actual.Credentials)
	seen := make(map[types.CredentialType]bool, len(expected.CredentialTypes)+len(actual.CredentialTypes))
	for t := range expected.CredentialTypes {
		seen[t] = true
	}
	for t := range actual.CredentialTypes {
		seen[t] = true
	}
	credTypes := make([]string, 0, len(seen))
	for t := range seen {
		credTypes = append(credTypes, string(t))
	}
	sort.Strings(credTypes)
	for _, name := range credTypes {
		t := types.CredentialType(name)
		check("credentials["+name+"]", expected.CredentialTypes[t], actual.CredentialTypes[t])
	}
	check("packages", expected.Packages, actual.Packages)
	check("grains", expected.Grains, actual.Grains)
	check("grants", expected.Grants, actual.Grants)
	check("invites", expected.Invites, actual.Invites)
	check("apiTokens", expected.APITokens, actual.APITokens)
	check("orgs", expected.Orgs, actual.Orgs)
	check("orgAdmins", expected.OrgAdmins, actual.OrgAdmins)
	check("publishedSites", expected.PublishedSites, actual.PublishedSites)
	if len(mismatches) != 0 {
		return fmt.Errorf("%w: %s", ErrVerificationMismatch, strings.Join(mismatches, "; "))
	}
	return nil
}

// readSnapshotCollection calls fn for every BSON document in one snapshot
// collection file. An optional collection that is absent is not an error.
func readSnapshotCollection(snapshotDir, collection string, optional bool, fn func(bson.Raw) error) error {
	f, err := os.Open(filepath.Join(snapshotDir, collection))
	if err != nil {
		if optional && os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer func() { _ = f.Close() }()
	it := iter{r: f}
	for {
		raw, err := it.readValue()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := fn(raw); err != nil {
			return err
		}
	}
}

// expectedCounts computes the counts a faithful import of snapshotDir must
// produce, by reading the snapshot collections directly. It mirrors the
// importer's mappings and skip rules without touching a database: packages,
// grains and invites are one row per document; accounts and credentials are
// classified like importUsers; grants and API tokens are resolved against the
// snapshot's own accounts, grains and cached view info the way importGrains
// and importApiTokens resolve them against the database. Documents the
// importer skips (unsupported credential services, unresolvable permissions,
// revoked/expired/saved tokens, share links, ...) are not counted here either,
// because the importer warns about them instead of importing them.
func expectedCounts(snapshotDir string) (Summary, error) {
	var s Summary
	err := exn.Try0(func(throw exn.Thrower) {
		accountIDs := make(map[types.AccountID]bool)
		throw(readSnapshotCollection(snapshotDir, "users", false, func(raw bson.Raw) error {
			u, err := decodeUser(raw)
			if err != nil {
				return err
			}
			switch u.Type {
			case "account":
				accountIDs[types.AccountID(u.ID)] = true
				s.Accounts++
				switch u.Role {
				case types.RoleAdmin:
					s.Admins++
				case types.RoleUser:
					s.Users++
				default:
					s.Visitors++
				}
			case "credential":
				// Same precedence as importUsers: the first non-empty
				// supported service decides the credential's type.
				switch {
				case u.Services.Dev.Name != "":
					s.countCredential(types.DevCredential)
				case u.Services.Email.Email != "":
					s.countCredential(types.EmailCredential)
				case u.Services.Google.ID != "":
					s.countCredential(types.GoogleCredential)
				case u.Services.Github.ID != "":
					s.countCredential(types.GitHubCredential)
				case u.Services.LDAP.ID != "":
					s.countCredential(types.LDAPCredential)
				case u.Services.SAML.ID != "":
					s.countCredential(types.SAMLCredential)
				}
			}
			return nil
		}))

		throw(readSnapshotCollection(snapshotDir, "packages", false, func(raw bson.Raw) error {
			s.Packages++
			return nil
		}))

		sawDomain := make(map[string]bool)
		throw(readSnapshotCollection(snapshotDir, "organization", true, func(raw bson.Raw) error {
			doc, err := decodeOrganization(raw)
			if err != nil {
				return err
			}
			domain := strings.ToLower(strings.TrimSpace(doc.Domain))
			if doc.ID == "" || doc.Name == "" || !strings.Contains(domain, ".") ||
				strings.ContainsAny(domain, " @") {
				return nil
			}
			if sawDomain[domain] {
				return nil
			}
			sawDomain[domain] = true
			s.Orgs++
			return nil
		}))

		grainOwners := make(map[types.GrainID]types.AccountID)
		viewInfos := make(map[types.GrainID]decodedGrainViewInfo)
		type grainShares struct {
			grainID types.GrainID
			owner   types.AccountID
			shares  []legacyGrainShare
		}
		var allShares []grainShares
		throw(readSnapshotCollection(snapshotDir, "grains", false, func(raw bson.Raw) error {
			doc, err := decodeGrainDoc(raw)
			if err != nil {
				return err
			}
			grain := doc.Grain
			s.Grains++
			grainOwners[grain.GrainID] = grain.OwnerID
			if doc.HaveViewInfo {
				viewInfos[grain.GrainID] = doc.ViewInfo
			}
			if doc.PublicID != "" && grain.OwnerID != "" {
				s.PublishedSites++
			}
			allShares = append(allShares, grainShares{
				grainID: grain.GrainID,
				owner:   grain.OwnerID,
				shares:  doc.Shares,
			})
			return nil
		}))

		throw(readSnapshotCollection(snapshotDir, "signupKeys", true, func(raw bson.Raw) error {
			key, err := decodeSignupKey(raw)
			if err != nil {
				return err
			}
			if key.ID == "" {
				return nil
			}
			s.Invites++
			return nil
		}))

		// Legacy `users` arrays on grain documents, mirroring importGrains.
		for _, gs := range allShares {
			for _, share := range gs.shares {
				if share.Grantee == "" || share.Grantee == gs.owner {
					continue
				}
				if !accountIDs[share.Grantee] || !accountIDs[gs.owner] {
					continue
				}
				s.Grants++
			}
		}

		// apiTokens, mirroring importApiTokens.
		now := time.Now()
		throw(readSnapshotCollection(snapshotDir, "apiTokens", true, func(raw bson.Raw) error {
			doc, err := decodeAPITokenDoc(raw, now)
			if err != nil {
				return err
			}
			if doc.IsWebkey {
				if doc.Skip || doc.GrainID == "" || doc.IsSharing {
					return nil
				}
				hash, err := base64.StdEncoding.DecodeString(doc.DocID)
				if err != nil || len(hash) != 32 {
					return nil
				}
				if doc.Grantor == "" || !accountIDs[doc.Grantor] {
					return nil
				}
				if _, ok := grainOwners[doc.GrainID]; !ok {
					return nil
				}
				if _, ok := doc.Role.permissions(viewInfos[doc.GrainID]); !ok {
					return nil
				}
				s.APITokens++
				return nil
			}
			if doc.Skip || doc.GrainID == "" || doc.Grantee == "" {
				return nil
			}
			owner, ok := grainOwners[doc.GrainID]
			if !ok {
				return nil
			}
			if doc.Grantee == owner {
				return nil
			}
			grantor := doc.Grantor
			if grantor == "" {
				grantor = owner
			}
			if !accountIDs[doc.Grantee] || !accountIDs[grantor] {
				return nil
			}
			if _, ok := doc.Role.permissions(viewInfos[doc.GrainID]); !ok {
				return nil
			}
			s.Grants++
			return nil
		}))
	})
	return s, err
}
