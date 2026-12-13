package servermain

import (
	"errors"
	"strings"
	"unicode/utf8"

	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/auth"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// errCredentialTaken is the return value of createAccount when the credential
// was linked concurrently between the caller's pre-check and the insert. Its
// account wins; the caller logs in to it instead of creating a second one.
var errCredentialTaken = errors.New("credential already linked")

// createAccount inserts a new account and links cred to it inside tx. The
// caller commits. accountID is random, as it always has been for
// provider-created accounts.
func createAccount(
	tx database.Tx,
	role types.Role,
	profile identity.Profile,
	cred types.Credential,
) (types.AccountID, error) {
	accountID := types.AccountID(tokenutil.Gen128Base64())
	if err := tx.AddAccount(database.NewAccount{
		ID:      accountID,
		Role:    role,
		Profile: profile,
	}); err != nil {
		return "", err
	}
	err := tx.AddCredential(database.NewCredential{
		AccountID:  accountID,
		Login:      true,
		Credential: cred,
	})
	if isUniqueCredentialError(err) {
		return "", errCredentialTaken
	}
	if err != nil {
		return "", err
	}
	return accountID, nil
}

// profileForLogin builds the profile of an account created by a provider
// login: the provider's display name plus a handle derived from the email's
// local part (R5). The handle is left empty when the derived one is unusable,
// so the user is asked for one on the profile page instead of being given a
// nonsense value.
func profileForLogin(displayName, email string) (identity.Profile, error) {
	name := sanitizeDisplayName(displayName)
	if name == "" {
		// Providers always send a name, but a profile with no name is a
		// broken record: the profile page requires one.
		name = "Tempest user"
	}
	return buildProfile(name, handleFromEmail(email), identity.Profile_Pronouns_neutral)
}

// sanitizeDisplayName trims the provider's name and truncates it to the length
// the profile editor accepts, so a long legal name does not create a profile
// the user cannot save.
func sanitizeDisplayName(name string) string {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) {
		return ""
	}
	if utf8.RuneCountInString(name) > displayNameMaxLen {
		runes := []rune(name)
		name = strings.TrimSpace(string(runes[:displayNameMaxLen]))
	}
	return name
}

// handleFromEmail derives a preferred handle from an email local part:
// lowercased, characters outside [a-z0-9_] replaced with underscores, no
// leading digit or underscore, at most handleMaxLen bytes. It returns "" when
// the result fails validation (too short, for instance), which callers treat
// as "no suggested handle".
func handleFromEmail(email string) string {
	local := email
	if i := strings.IndexByte(local, '@'); i >= 0 {
		local = local[:i]
	}
	var b strings.Builder
	for _, r := range strings.ToLower(local) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	h := strings.TrimLeft(b.String(), "0123456789_")
	if len(h) > handleMaxLen {
		h = h[:handleMaxLen]
	}
	if validateHandle(h) != "" {
		return ""
	}
	return h
}

// fillEmptyProfile applies the provider's display name and derived handle to
// an existing account only where the stored profile has nothing (R6). A user
// who already set a name or handle keeps it, so a first link never rewrites
// profile data.
func fillEmptyProfile(tx database.Tx, accountID types.AccountID, res auth.Result) error {
	profile, err := tx.AccountProfile(accountID)
	if err != nil {
		return err
	}
	nameField, err := profile.DisplayName()
	if err != nil {
		return err
	}
	name, err := nameField.DefaultText()
	if err != nil {
		return err
	}
	handle, err := profile.PreferredHandle()
	if err != nil {
		return err
	}
	newName, newHandle := name, handle
	if strings.TrimSpace(newName) == "" {
		newName = sanitizeDisplayName(res.DisplayName)
	}
	if newHandle == "" {
		newHandle = handleFromEmail(res.Email)
	}
	if newName == name && newHandle == handle {
		return nil
	}
	if newName == "" {
		newName = "Tempest user"
	}
	updated, err := buildProfile(newName, newHandle, profile.Pronouns())
	if err != nil {
		return err
	}
	return tx.SetAccountProfile(accountID, updated)
}
