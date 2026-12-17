package database

// This file contains SQL query wrappers for queries_grants.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"errors"
	"fmt"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// ErrNoGrant is returned when an account holds no (live) grant on a grain.
// Callers should treat it as an authorization outcome, not a database
// failure.
var ErrNoGrant = errors.New("account has no grant on grain")

// ErrNoSuchGrain is returned when an operation names a grain id that has no
// row in the grains table. Callers should treat it as a not-found outcome,
// not a database failure.
var ErrNoSuchGrain = errors.New("no such grain")

// AccountGrainPermissions returns the union (bitwise OR) of every live grant
// the account holds on the grain's root view.
//
// An account may hold more than one grant on the same grain (e.g. a share
// link was redeemed twice, or the owner added a named grant as well); the
// resulting access is the union of all of them. It unions both grant sources
// (M2-04): link-derived keyringEntries and named `grants` rows.
// If the account holds no grant, ErrNoGrant is returned.
func (tx Tx) AccountGrainPermissions(accountID types.AccountID, grainID types.GrainID) (permissions []bool, err error) {
	rows, err := tx.sqlTx.Query(
		`SELECT
			keyringEntries.appPermissions
		FROM
			sturdyRefs
			JOIN keyringEntries ON keyringEntries.sha256 = sturdyRefs.sha256
		WHERE
			sturdyRefs.grainId = ?
			AND sturdyRefs.objectId is null
			AND sturdyRefs.ownerType = 'userkeyring'
			AND sturdyRefs.owner = ?
			-- expires is nullable in the schema; a NULL means "never
			-- expires":
			AND (sturdyRefs.expires is null OR sturdyRefs.expires > ?)
		UNION ALL
		SELECT
			grants.appPermissions
		FROM
			grants
		WHERE
			grants.grainId = ?
			AND grants.granteeId = ?
		`,
		grainID,
		accountID,
		time.Now().Unix(),
		grainID,
		accountID,
	)
	if err != nil {
		return nil, exc.WrapError("AccountGrainPermissions", err)
	}
	defer func() { _ = rows.Close() }()

	var union []bool
	for rows.Next() {
		var perm string
		if err := rows.Scan(&perm); err != nil {
			return nil, err
		}
		bits, err := parsePermissions(perm)
		if err != nil {
			return nil, err
		}
		if len(bits) > len(union) {
			union = append(union, make([]bool, len(bits)-len(union))...)
		}
		for i, b := range bits {
			union[i] = union[i] || b
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if union == nil {
		return nil, ErrNoGrant
	}
	return union, nil
}

// Grant is one named share of a grain to an account (M2-04): the storage
// shape of one `grants` row. A grant carries provenance (grantor, note,
// creation time) that a keyring entry does not, and is stored separately so
// two grantors can each grant and revoke their own.
type Grant struct {
	GrainID     types.GrainID
	GranteeID   types.AccountID
	GrantorID   types.AccountID
	Permissions []bool
	Note        string
	CreatedAt   time.Time
}

// AddGrant inserts (or updates) the named grant from grantorID to granteeID
// on grainID. Re-adding the same (grain, grantee, grantor) replaces the
// permission set and note; the original creation time is kept.
func (tx Tx) AddGrant(g Grant) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO grants
			(grainId, granteeId, grantorId, appPermissions, note, createdAt)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(grainId, granteeId, grantorId) DO UPDATE SET
			appPermissions = excluded.appPermissions,
			note = excluded.note
		`,
		g.GrainID,
		g.GranteeID,
		g.GrantorID,
		fmtPermissions(g.Permissions),
		g.Note,
		g.CreatedAt.Unix(),
	)
	return exc.WrapError("AddGrant", err)
}

// GrantsForGrain returns every named grant on the grain, oldest first. The
// caller is responsible for the owner/admin authorization check; this method
// does not filter by grantor.
func (tx Tx) GrantsForGrain(grainID types.GrainID) ([]Grant, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT grainId, granteeId, grantorId, appPermissions, note, createdAt
		FROM grants
		WHERE grainId = ?
		ORDER BY createdAt, granteeId, grantorId`,
		grainID,
	)
	if err != nil {
		return nil, exc.WrapError("GrantsForGrain", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Grant
	for rows.Next() {
		var (
			perm    string
			created int64
			g       Grant
		)
		if err := rows.Scan(
			&g.GrainID, &g.GranteeID, &g.GrantorID, &perm, &g.Note, &created,
		); err != nil {
			return nil, exc.WrapError("GrantsForGrain", err)
		}
		bits, err := parsePermissions(perm)
		if err != nil {
			return nil, err
		}
		g.Permissions = bits
		if created != 0 {
			g.CreatedAt = time.Unix(created, 0)
		}
		ret = append(ret, g)
	}
	return ret, exc.WrapError("GrantsForGrain", rows.Err())
}

// RemoveGrant deletes the grantorID's grant to granteeID on grainID. Grants
// from other grantors are untouched, so two grantors can revoke
// independently. It is idempotent.
func (tx Tx) RemoveGrant(
	grainID types.GrainID,
	granteeID types.AccountID,
	grantorID types.AccountID,
) error {
	_, err := tx.sqlTx.Exec(
		`DELETE FROM grants
		WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
		grainID, granteeID, grantorID,
	)
	return exc.WrapError("RemoveGrant", err)
}

// GrainOwner returns the account id of the owner of the given grain.
func (tx Tx) GrainOwner(grainID types.GrainID) (accountID types.AccountID, err error) {
	err = tx.sqlTx.QueryRow(
		`SELECT ownerId FROM grains WHERE id = ?`,
		grainID,
	).Scan(&accountID)
	err = exc.WrapError("GrainOwner", err)
	return
}

// parsePermissions parses a string like "ttfftf" from the database into a
// slice of booleans. Returns an error if any characters other than 't'
// and 'f' are in the string.
func parsePermissions(s string) ([]bool, error) {
	ret := make([]bool, len(s))
	for i := range s {
		switch s[i] {
		case 't':
			ret[i] = true
		case 'f':
			ret[i] = false
		default:
			return nil, fmt.Errorf(
				"error: invalid permissions string in database: %q",
				s,
			)
		}
	}
	return ret, nil
}

// Inverse of parse permissions
func fmtPermissions(perm []bool) string {
	buf := make([]byte, len(perm))
	for i := range perm {
		if perm[i] {
			buf[i] = 't'
		} else {
			buf[i] = 'f'
		}
	}
	return string(buf)
}

// unionPermissions returns the element-wise OR of a and b, with the length of
// the longer slice. Permissions are bitfields indexed by the app's permission
// list, so the result must keep every index either side defines. An empty
// slice contributes nothing.
func unionPermissions(a, b []bool) []bool {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	ret := make([]bool, n)
	for i := range ret {
		ret[i] = (i < len(a) && a[i]) || (i < len(b) && b[i])
	}
	return ret
}
