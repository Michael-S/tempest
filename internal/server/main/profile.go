package servermain

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/identity"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

const (
	displayNameMaxLen = 64
	handleMinLen      = 3
	handleMaxLen      = 32
	profileBodyLimit  = 16 << 10
)

// parsePronouns maps the JSON form of identity.Profile.Pronouns to the enum.
// The empty string means "neutral", which is the schema's default, so a client
// that does not know about pronouns can omit the field.
func parsePronouns(s string) (identity.Profile_Pronouns, bool) {
	switch s {
	case "", "neutral":
		return identity.Profile_Pronouns_neutral, true
	case "male":
		return identity.Profile_Pronouns_male, true
	case "female":
		return identity.Profile_Pronouns_female, true
	case "robot":
		return identity.Profile_Pronouns_robot, true
	default:
		return identity.Profile_Pronouns_neutral, false
	}
}

// validateDisplayName returns a user-facing message for an invalid name, or
// the empty string. Names are not unique (identity.capnp), so there is no
// lookup here.
func validateDisplayName(name string) string {
	if !utf8.ValidString(name) {
		return "display name is not valid UTF-8"
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "display name must not contain control characters"
		}
	}
	n := utf8.RuneCountInString(name)
	if n == 0 {
		return "display name is required"
	}
	if n > displayNameMaxLen {
		return fmt.Sprintf("display name must be at most %d characters", displayNameMaxLen)
	}
	return ""
}

// validateHandle enforces the format promised by identity.capnp:
// lowercase letters, digits and underscores; 3-32 characters; not starting
// with a digit. Uniqueness is deliberately not checked.
func validateHandle(handle string) string {
	if len(handle) < handleMinLen || len(handle) > handleMaxLen {
		return fmt.Sprintf("handle must be %d-%d characters", handleMinLen, handleMaxLen)
	}
	if handle[0] >= '0' && handle[0] <= '9' {
		return "handle must not start with a digit"
	}
	for i := 0; i < len(handle); i++ {
		c := handle[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return "handle may contain only lowercase letters, digits and underscores"
	}
	return ""
}

// buildProfile returns a fresh Profile message populated with the editable
// fields. It is always built in a new message: the stored profile is decoded
// from a packed segment whose remaining capacity is unknown, and overwriting a
// longer handle in place could fail.
func buildProfile(displayName, handle string, pronouns identity.Profile_Pronouns) (identity.Profile, error) {
	_, seg := capnp.NewSingleSegmentMessage(nil)
	profile, err := identity.NewRootProfile(seg)
	if err != nil {
		return identity.Profile{}, err
	}
	dn, err := profile.NewDisplayName()
	if err != nil {
		return identity.Profile{}, err
	}
	if err := dn.SetDefaultText(displayName); err != nil {
		return identity.Profile{}, err
	}
	if err := profile.SetPreferredHandle(handle); err != nil {
		return identity.Profile{}, err
	}
	profile.SetPronouns(pronouns)
	return profile, nil
}

// accountProfileJSON is the wire shape of GET/POST /account/profile.
type accountProfileJSON struct {
	AccountID   string `json:"accountId"`
	DisplayName string `json:"displayName"`
	Handle      string `json:"handle"`
	Pronouns    string `json:"pronouns"`
	AvatarURL   string `json:"avatarUrl"`
}

// profileJSON converts a stored profile to its JSON form. avatarUrl is empty
// until an avatar has been uploaded; the route would 404 otherwise.
func (s *server) profileJSON(accountID types.AccountID, profile identity.Profile) (accountProfileJSON, error) {
	displayNameStruct, err := profile.DisplayName()
	if err != nil {
		return accountProfileJSON{}, err
	}
	displayName, err := displayNameStruct.DefaultText()
	if err != nil {
		return accountProfileJSON{}, err
	}
	handle, err := profile.PreferredHandle()
	if err != nil {
		return accountProfileJSON{}, err
	}
	out := accountProfileJSON{
		AccountID:   string(accountID),
		DisplayName: displayName,
		Handle:      handle,
		Pronouns:    profile.Pronouns().String(),
	}
	if s.avatarExists(accountID) {
		out.AvatarURL = s.avatarURL(accountID, avatarSize64)
	}
	return out, nil
}

// handleGetProfile implements GET /account/profile.
func (s *server) handleGetProfile(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("get profile: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not read your profile")
		return
	}
	defer tx.Rollback()
	profile, err := tx.AccountProfile(accountID)
	if errors.Is(err, database.ErrNoSuchAccount) {
		s.writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err != nil {
		s.log.Error("get profile", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not read your profile")
		return
	}
	out, err := s.profileJSON(accountID, profile)
	if err != nil {
		s.log.Error("get profile: decoding profile", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not read your profile")
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// profileUpdate is the request body of POST /account/profile. Every field is
// optional, so the shell can save one control without resending the others.
type profileUpdate struct {
	DisplayName *string `json:"displayName"`
	Handle      *string `json:"handle"`
	Pronouns    *string `json:"pronouns"`
}

// handleUpdateProfile implements POST /account/profile. The whole profile is
// rewritten in one UPDATE; validation happens against the resulting values so
// a partial update cannot leave an invalid combination.
func (s *server) handleUpdateProfile(w http.ResponseWriter, req *http.Request) {
	_, accountID, ok := s.requireSession(w, req)
	if !ok {
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, profileBodyLimit)
	var update profileUpdate
	dec := json.NewDecoder(req.Body)
	if err := dec.Decode(&update); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid profile request")
		return
	}
	if update.DisplayName == nil && update.Handle == nil && update.Pronouns == nil {
		s.writeJSONError(w, http.StatusBadRequest, "no profile fields to update")
		return
	}

	tx, err := s.db.Begin()
	if err != nil {
		s.log.Error("update profile: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not save your profile")
		return
	}
	defer tx.Rollback()
	current, err := tx.AccountProfile(accountID)
	if errors.Is(err, database.ErrNoSuchAccount) {
		s.writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err != nil {
		s.log.Error("update profile: reading current profile", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not save your profile")
		return
	}

	currentDisplayName, err := current.DisplayName()
	if err != nil {
		s.writeJSONError(w, http.StatusInternalServerError, "could not save your profile")
		return
	}
	displayName, err := currentDisplayName.DefaultText()
	if err != nil {
		s.writeJSONError(w, http.StatusInternalServerError, "could not save your profile")
		return
	}
	handle, err := current.PreferredHandle()
	if err != nil {
		s.writeJSONError(w, http.StatusInternalServerError, "could not save your profile")
		return
	}
	if update.DisplayName != nil {
		displayName = strings.TrimSpace(*update.DisplayName)
	}
	if update.Handle != nil {
		handle = strings.TrimSpace(*update.Handle)
	}
	pronouns := current.Pronouns()
	if update.Pronouns != nil {
		var valid bool
		pronouns, valid = parsePronouns(*update.Pronouns)
		if !valid {
			s.writeJSONError(w, http.StatusBadRequest,
				"pronouns must be neutral, male, female or robot")
			return
		}
	}
	if msg := validateDisplayName(displayName); msg != "" {
		s.writeJSONError(w, http.StatusBadRequest, msg)
		return
	}
	if msg := validateHandle(handle); msg != "" {
		s.writeJSONError(w, http.StatusBadRequest, msg)
		return
	}

	profile, err := buildProfile(displayName, handle, pronouns)
	if err != nil {
		s.log.Error("update profile: building profile", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not save your profile")
		return
	}
	if err := tx.SetAccountProfile(accountID, profile); err != nil {
		s.log.Error("update profile: writing profile", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not save your profile")
		return
	}
	if err := tx.Commit(); err != nil {
		s.log.Error("update profile: commit", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not save your profile")
		return
	}

	out, err := s.profileJSON(accountID, profile)
	if err != nil {
		s.log.Error("update profile: formatting response", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not save your profile")
		return
	}
	s.writeJSON(w, http.StatusOK, out)
}

// applyProfileToUserInfo copies a stored profile into a UserInfo. The two
// callers (the grain session path and identity.getProfile) share it so the
// app sees the same name, handle and picture in both.
func (s *server) applyProfileToUserInfo(
	userInfo identity.UserInfo,
	accountID types.AccountID,
	profile identity.Profile,
) error {
	displayName, err := profile.DisplayName()
	if err != nil {
		return err
	}
	if err := userInfo.SetDisplayName(displayName); err != nil {
		return err
	}
	handle, err := profile.PreferredHandle()
	if err != nil {
		return err
	}
	if err := userInfo.SetPreferredHandle(handle); err != nil {
		return err
	}
	userInfo.SetPronouns(profile.Pronouns())
	pictureURL := ""
	if s.avatarExists(accountID) {
		pictureURL = s.avatarURL(accountID, avatarSize64)
	}
	return userInfo.SetPictureUrl(pictureURL)
}
