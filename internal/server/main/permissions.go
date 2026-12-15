package servermain

import (
	"errors"
	"fmt"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// ErrNoAccess is returned when an account has no grant at all on a grain.
// Callers should map it to an authorization failure (HTTP 403), not a
// server error.
var ErrNoAccess = errors.New("no access to grain")

// ErrInsufficientRole is returned when an operation requires a role the
// account does not have (e.g. a visitor trying to install an app or create a
// grain). It is an authorization outcome, presented to the user as a normal
// UI error, not an internal failure.
var ErrInsufficientRole = errors.New(
	"your account is a visitor; ask an admin to grant the user role",
)

// packageAccessibleTo reports whether the account may create grains from pkg.
// A global package (NULL owner) is usable by everyone; a private package only
// by its owner; an admin may use any installed package. The capability that
// carries a package (Package.controller) can outlive the list that produced
// it, so callers must check this rather than rely on list filtering alone.
func packageAccessibleTo(
	role types.Role,
	accountID types.AccountID,
	pkg database.Package,
) bool {
	return role.Encompasses(types.RoleAdmin) ||
		pkg.Owner == "" || pkg.Owner == accountID
}

// lookupPermissions fetches an account's raw permissions on a grain, without
// sizing them to the app's current permission list (which is not known until
// the grain's container has booted).
//
// isOwner reports whether the account owns the grain; if so, perms is nil and
// callers must treat every permission as granted (the schema allows a keyring
// entry narrower than the owner's actual rights; see schema.go).
//
// ErrNoAccess is returned if the account holds no grant at all.
func lookupPermissions(
	tx database.Tx,
	accountID types.AccountID,
	grainID types.GrainID,
) (isOwner bool, perms []bool, err error) {
	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		return false, nil, fmt.Errorf("resolving grain owner: %w", err)
	}
	if owner == accountID {
		return true, nil, nil
	}
	perms, err = tx.AccountGrainPermissions(accountID, grainID)
	if errors.Is(err, database.ErrNoGrant) {
		return false, nil, ErrNoAccess
	}
	if err != nil {
		return false, nil, fmt.Errorf("fetching grain permissions: %w", err)
	}
	return false, perms, nil
}

// resolvePermissions returns the permissions the account holds on the grain,
// sized to n, the number of permissions the app currently defines. The
// owner always gets all of them; everyone else gets the union of their live
// grants, padded with false or truncated to n.
func resolvePermissions(
	tx database.Tx,
	accountID types.AccountID,
	grainID types.GrainID,
	n int,
) ([]bool, error) {
	isOwner, perms, err := lookupPermissions(tx, accountID, grainID)
	if err != nil {
		return nil, err
	}
	out := make([]bool, n)
	if isOwner {
		for i := range out {
			out[i] = true
		}
		return out, nil
	}
	copy(out, perms)
	return out, nil
}

// sizePermissions returns p padded with false (or truncated) to n entries.
// Web sessions size a stored permission set to the app's current permission
// list the same way resolvePermissions sizes a live grant.
func sizePermissions(p []bool, n int) []bool {
	out := make([]bool, n)
	copy(out, p)
	return out
}

// permissionsString encodes a permission set as a stable t/f string for a
// session cache key. Callers prefix it so it cannot collide with the live-grant
// digest ("owner" or a t/f string of the raw grant).
func permissionsString(p []bool) string {
	buf := make([]byte, len(p))
	for i, granted := range p {
		if granted {
			buf[i] = 't'
		} else {
			buf[i] = 'f'
		}
	}
	return string(buf)
}

// permissionsDigest returns a stable string describing the account's raw
// permissions on the grain. It is used as part of the grain session cache key
// so that revoking or widening a grant is visible on the next request. It
// deliberately does not depend on the app's permission count, which is only
// known once a container has booted; "owner" cannot collide with the t/f
// encoding.
func permissionsDigest(
	tx database.Tx,
	accountID types.AccountID,
	grainID types.GrainID,
) (string, error) {
	isOwner, perms, err := lookupPermissions(tx, accountID, grainID)
	if err != nil {
		return "", err
	}
	if isOwner {
		return "owner", nil
	}
	buf := make([]byte, len(perms))
	for i, p := range perms {
		if p {
			buf[i] = 't'
		} else {
			buf[i] = 'f'
		}
	}
	return string(buf), nil
}
