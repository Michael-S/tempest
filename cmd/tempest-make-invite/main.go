// tempest-make-invite issues a signup invite without the admin UI. It is the
// only way to bootstrap an admin account on a fresh install: run it once,
// follow the printed URL, and sign up.
//
// Only the sha256 of the token is stored; the printed URL is the only copy.
package main

import (
	"flag"
	"fmt"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/settings"
	"zenhack.net/go/tempest/internal/server/tokenutil"
	"zenhack.net/go/util"
)

var (
	roleStr    = flag.String("role", string(types.RoleUser), "role the invitee should get (visitor|user|admin)")
	note       = flag.String("note", "", `note shown on the admin page (default "cli")`)
	email      = flag.String("email", "", "email address the invite is for (optional)")
	expiryDays = flag.Int("expiry-days", 7, "days until the invite expires; 0 means never")
)

// inviteOptions is the command's input, factored out so the invite creation
// can be tested without the configured database path.
type inviteOptions struct {
	Role       types.Role
	Note       string
	Email      string
	ExpiryDays int
}

func main() {
	flag.Parse()

	db, err := database.Open()
	util.Chkfatal(err)
	defer func() { _ = db.Close() }()

	baseURL := settings.NewLayered(db).GetString("BASE_URL")
	url, err := createInvite(db, inviteOptions{
		Role:       types.Role(*roleStr),
		Note:       *note,
		Email:      *email,
		ExpiryDays: *expiryDays,
	}, baseURL, time.Now())
	util.Chkfatal(err)
	fmt.Println(url)
}

// createInvite stores a single-use invite and returns its URL. baseURL is
// read from the same layered settings source the server uses, so the printed
// link matches the configured (or stored) address.
//
// A headless invite has no logged-in admin to attribute. If the server has an
// admin, attribute it; otherwise leave createdBy NULL (the column is nullable
// for exactly this case).
func createInvite(db database.DB, opts inviteOptions, baseURL string, now time.Time) (string, error) {
	if !opts.Role.IsValid() {
		return "", fmt.Errorf("invalid role: %s", opts.Role)
	}
	if opts.ExpiryDays < 0 {
		return "", fmt.Errorf("expiry-days must not be negative")
	}
	inviteNote := opts.Note
	if inviteNote == "" {
		inviteNote = "cli"
	}

	var expiresAt time.Time
	if opts.ExpiryDays > 0 {
		expiresAt = now.Add(time.Duration(opts.ExpiryDays) * (24 * time.Hour))
	}
	token := tokenutil.Gen128Base64()

	tx, err := db.BeginWrite()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	createdBy, _, err := tx.FirstAdminAccountID()
	if err != nil {
		return "", err
	}
	if err := tx.CreateInvite(database.Invite{
		TokenHash: tokenutil.HashToken(token),
		Role:      opts.Role,
		Note:      inviteNote,
		Email:     opts.Email,
		CreatedBy: createdBy,
		CreatedAt: now,
		ExpiresAt: expiresAt,
	}); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return baseURL + "/signup/" + token, nil
}
