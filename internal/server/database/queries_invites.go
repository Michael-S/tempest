package database

// This file contains SQL query wrappers for queries_invites.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"database/sql"
	"errors"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// ErrNoSuchInvite is returned when a token names no invite row, either
// because it never existed or because it was revoked.
var ErrNoSuchInvite = errors.New("no such invite")

// ErrInviteUsed is returned when a redemption loses the race for a
// single-use invite, or names an invite that was already redeemed.
var ErrInviteUsed = errors.New("invite has already been used")

// ErrInviteExpired is returned when an invite's expiresAt is in the past.
var ErrInviteExpired = errors.New("invite has expired")

// Invite is a row in the invites table. Only the sha256 of the token is
// stored; the caller keeps the plaintext token for the URL it hands out.
//
// ExpiresAt and UsedAt are zero for "never expires" and "not used"
// respectively.
type Invite struct {
	TokenHash []byte
	Role      types.Role
	Note      string
	Email     string

	// CreatedBy is empty for headless invites (the CLI or the legacy
	// importer), which have no logged-in admin to attribute.
	CreatedBy types.AccountID
	CreatedAt time.Time
	ExpiresAt time.Time

	// UsedBy is empty when the redeem path could not identify the
	// account (legacy imports record only that the key was used).
	UsedBy types.AccountID
	UsedAt time.Time
}

// Used reports whether the invite has been redeemed.
func (i Invite) Used() bool { return !i.UsedAt.IsZero() }

// Expired reports whether the invite has passed its expiry at now. A zero
// ExpiresAt never expires.
func (i Invite) Expired(now time.Time) bool {
	return !i.ExpiresAt.IsZero() && now.After(i.ExpiresAt)
}

const inviteColumns = `tokenHash, role, note, email, createdBy, createdAt, expiresAt, usedBy, usedAt`

// scanInvite reads one row in inviteColumns order.
func scanInvite(row interface{ Scan(...any) error }) (Invite, error) {
	var (
		inv       Invite
		createdBy sql.NullString
		createdAt int64
		expiresAt sql.NullInt64
		usedBy    sql.NullString
		usedAt    sql.NullInt64
	)
	err := row.Scan(
		&inv.TokenHash, &inv.Role, &inv.Note, &inv.Email,
		&createdBy, &createdAt, &expiresAt, &usedBy, &usedAt,
	)
	if err != nil {
		return Invite{}, err
	}
	inv.CreatedBy = types.AccountID(createdBy.String)
	inv.CreatedAt = time.Unix(createdAt, 0)
	if expiresAt.Valid {
		inv.ExpiresAt = time.Unix(expiresAt.Int64, 0)
	}
	inv.UsedBy = types.AccountID(usedBy.String)
	if usedAt.Valid {
		inv.UsedAt = time.Unix(usedAt.Int64, 0)
	}
	return inv, nil
}

// CreateInvite inserts a new invite. The caller generates the token and
// passes tokenutil.HashToken(token).
func (tx Tx) CreateInvite(inv Invite) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO invites
			( tokenHash
			, role
			, note
			, email
			, createdBy
			, createdAt
			, expiresAt
			, usedBy
			, usedAt
			)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		inv.TokenHash,
		inv.Role,
		inv.Note,
		inv.Email,
		nullAccountID(inv.CreatedBy),
		inv.CreatedAt.Unix(),
		unixOrNull(inv.ExpiresAt),
		nullAccountID(inv.UsedBy),
		unixOrNull(inv.UsedAt),
	)
	return exc.WrapError("CreateInvite", err)
}

// InviteByToken returns the invite whose token hashes to tokenHash, or
// ErrNoSuchInvite.
func (tx Tx) InviteByToken(tokenHash []byte) (Invite, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+inviteColumns+` FROM invites WHERE tokenHash = ?`,
		tokenHash,
	)
	inv, err := scanInvite(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Invite{}, ErrNoSuchInvite
	}
	return inv, exc.WrapError("InviteByToken", err)
}

// ListInvites returns every invite, newest first. Revoked invites are
// deleted, so they are not listed.
func (tx Tx) ListInvites() ([]Invite, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT ` + inviteColumns + ` FROM invites
		ORDER BY createdAt DESC, tokenHash`)
	if err != nil {
		return nil, exc.WrapError("ListInvites", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Invite
	for rows.Next() {
		inv, err := scanInvite(rows)
		if err != nil {
			return nil, exc.WrapError("ListInvites", err)
		}
		ret = append(ret, inv)
	}
	return ret, exc.WrapError("ListInvites", rows.Err())
}

// RevokeInvite deletes the invite. It reports whether a row was deleted; a
// second revoke of the same invite is false, not an error.
func (tx Tx) RevokeInvite(tokenHash []byte) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM invites WHERE tokenHash = ?`, tokenHash)
	if err != nil {
		return false, exc.WrapError("RevokeInvite", err)
	}
	n, err := res.RowsAffected()
	return n > 0, exc.WrapError("RevokeInvite", err)
}

// RedeemInvite marks the invite used by accountID and returns its role. It
// must run in the same transaction as the account and credential inserts:
// a half-created account with a used invite is unrecoverable.
//
// The UPDATE is the concurrency guard: only one caller can flip usedBy from
// NULL, and RowsAffected reports whether this caller won. The account row
// must already exist in this transaction, since usedBy references accounts.
func (tx Tx) RedeemInvite(tokenHash []byte, accountID types.AccountID, now time.Time) (types.Role, error) {
	inv, err := tx.InviteByToken(tokenHash)
	if err != nil {
		return "", err
	}
	if inv.Used() {
		return "", ErrInviteUsed
	}
	if inv.Expired(now) {
		return "", ErrInviteExpired
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE invites SET usedBy = ?, usedAt = ?
		WHERE tokenHash = ? AND usedBy IS NULL AND usedAt IS NULL`,
		accountID, now.Unix(), tokenHash,
	)
	if err != nil {
		return "", exc.WrapError("RedeemInvite", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", exc.WrapError("RedeemInvite", err)
	}
	if n != 1 {
		// Another redemption committed between the read and the write.
		return "", ErrInviteUsed
	}
	return inv.Role, nil
}
