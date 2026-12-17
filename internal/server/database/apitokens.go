package database

import (
	"database/sql"
	"errors"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// ErrNoSuchAPIToken is returned when a token hash names no apiTokens row.
var ErrNoSuchAPIToken = errors.New("no such API token")

// Delivery forms for an API token. A token accepts exactly one of them,
// chosen at creation (M6-03a R2/M6-03b R2): "host" means the token is the
// leading label of <token>.<root>; "bearer" means Authorization: Bearer.
const (
	APITokenDeliveryHost   = "host"
	APITokenDeliveryBearer = "bearer"
)

// ValidAPITokenDelivery reports whether s names a supported delivery form.
func ValidAPITokenDelivery(s string) bool {
	return s == APITokenDeliveryHost || s == APITokenDeliveryBearer
}

// APIToken is one row of apiTokens (M6-03a).
//
// TokenHash is the raw sha256 of the bearer token; the plaintext is never
// stored. GrainID is empty for an account-wide token (stored as NULL).
// Permissions is the t/f permission set fixed at creation (clamped to the
// creator's live permissions and the app's permission list); an account-wide
// token has an empty set and its permissions are re-resolved per grain at
// request time (M6-03b). Delivery is "host" or "bearer". ExpiresAt, LastUsedAt
// and RevokedAt are nil when unset.
type APIToken struct {
	TokenHash   []byte
	AccountID   types.AccountID
	GrainID     types.GrainID
	Label       string
	Permissions []bool
	Delivery    string
	CreatedAt   time.Time
	ExpiresAt   *time.Time
	LastUsedAt  *time.Time
	RevokedAt   *time.Time

	// GrainTitle is filled by listing queries only.
	GrainTitle string
}

// Revoked reports whether the token has been revoked.
func (t APIToken) Revoked() bool { return t.RevokedAt != nil }

// Expired reports whether the token has an expiry in the past.
func (t APIToken) Expired(now time.Time) bool {
	return t.ExpiresAt != nil && !t.ExpiresAt.After(now)
}

//nolint:gosec // column list is a SQL identifier constant, not a credential
const apiTokenColumns = `t.tokenHash, t.accountId, t.grainId, t.label,
	t.permissions, t.delivery, t.createdAt, t.expiresAt, t.lastUsedAt, t.revokedAt`

type apiTokenScanner interface {
	Scan(dest ...any) error
}

// scanAPIToken reads apiTokenColumns, plus an optional grain title column
// (the last selected column) when the query joins grains. The grain title is
// NULL for an account-wide token or a grain that is no longer present.
func scanAPIToken(row apiTokenScanner, withTitle bool) (APIToken, error) {
	var (
		tok        APIToken
		grainID    sql.NullString
		perms      string
		createdAt  int64
		expiresAt  sql.NullInt64
		lastUsedAt sql.NullInt64
		revokedAt  sql.NullInt64
		title      sql.NullString
	)
	dest := []any{
		&tok.TokenHash,
		&tok.AccountID,
		&grainID,
		&tok.Label,
		&perms,
		&tok.Delivery,
		&createdAt,
		&expiresAt,
		&lastUsedAt,
		&revokedAt,
	}
	if withTitle {
		dest = append(dest, &title)
	}
	if err := row.Scan(dest...); err != nil {
		return APIToken{}, err
	}
	tok.TokenHash = append([]byte(nil), tok.TokenHash...)
	tok.GrainID = types.GrainID(grainID.String)
	parsed, err := parsePermissions(perms)
	if err != nil {
		return APIToken{}, err
	}
	tok.Permissions = parsed
	tok.CreatedAt = time.Unix(createdAt, 0)
	if expiresAt.Valid {
		t := time.Unix(expiresAt.Int64, 0)
		tok.ExpiresAt = &t
	}
	if lastUsedAt.Valid {
		t := time.Unix(lastUsedAt.Int64, 0)
		tok.LastUsedAt = &t
	}
	if revokedAt.Valid {
		t := time.Unix(revokedAt.Int64, 0)
		tok.RevokedAt = &t
	}
	tok.GrainTitle = title.String
	return tok, nil
}

// AddAPIToken inserts one token row. The caller generates TokenHash (and the
// plaintext token) and must not have stored the plaintext anywhere.
func (tx Tx) AddAPIToken(t APIToken) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO apiTokens
			(tokenHash, accountId, grainId, label, permissions, delivery,
			 createdAt, expiresAt, lastUsedAt, revokedAt)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullBytes(t.TokenHash),
		string(t.AccountID),
		nullGrainID(t.GrainID),
		t.Label,
		fmtPermissions(t.Permissions),
		deliveryOrDefault(t.Delivery),
		t.CreatedAt.Unix(),
		unixOrNullPtr(t.ExpiresAt),
		unixOrNullPtr(t.LastUsedAt),
		unixOrNullPtr(t.RevokedAt),
	)
	return exc.WrapError("AddAPIToken", err)
}

func deliveryOrDefault(s string) string {
	if s == "" {
		return APITokenDeliveryHost
	}
	return s
}

func nullGrainID(id types.GrainID) any {
	if id == "" {
		return nil
	}
	return string(id)
}

func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func unixOrNullPtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Unix()
}

// APITokenByHash returns the row for a raw sha256 token hash, revoked or not;
// callers check Revoked()/Expired(). ErrNoSuchAPIToken means no row exists.
func (tx Tx) APITokenByHash(hash []byte) (APIToken, error) {
	if len(hash) == 0 {
		return APIToken{}, ErrNoSuchAPIToken
	}
	row := tx.sqlTx.QueryRow(
		`SELECT `+apiTokenColumns+`, g.title FROM apiTokens t
		LEFT JOIN grains g ON g.id = t.grainId
		WHERE t.tokenHash = ?`,
		hash,
	)
	tok, err := scanAPIToken(row, true)
	if errors.Is(err, sql.ErrNoRows) {
		return APIToken{}, ErrNoSuchAPIToken
	}
	if err != nil {
		return APIToken{}, exc.WrapError("APITokenByHash", err)
	}
	return tok, nil
}

// APITokensForAccount lists the account's non-revoked tokens (including
// expired ones, which the caller can identify by ExpiresAt), newest first.
// Revoked rows stay in the table for the audit trail but are not listed.
func (tx Tx) APITokensForAccount(accountID types.AccountID) ([]APIToken, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+apiTokenColumns+`, g.title FROM apiTokens t
		LEFT JOIN grains g ON g.id = t.grainId
		WHERE t.accountId = ? AND t.revokedAt IS NULL
		ORDER BY t.createdAt DESC, t.tokenHash ASC`,
		string(accountID),
	)
	if err != nil {
		return nil, exc.WrapError("APITokensForAccount", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []APIToken
	for rows.Next() {
		tok, err := scanAPIToken(rows, true)
		if err != nil {
			return nil, exc.WrapError("APITokensForAccount", err)
		}
		ret = append(ret, tok)
	}
	return ret, exc.WrapError("APITokensForAccount", rows.Err())
}

// RevokeAPIToken marks the account's live token with the given hash revoked.
// It reports whether a row was changed: an unknown token, another account's
// token, or an already-revoked token yields (false, nil).
func (tx Tx) RevokeAPIToken(hash []byte, accountID types.AccountID, now time.Time) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE apiTokens SET revokedAt = ?
		WHERE tokenHash = ? AND accountId = ? AND revokedAt IS NULL`,
		now.Unix(), hash, string(accountID),
	)
	if err != nil {
		return false, exc.WrapError("RevokeAPIToken", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("RevokeAPIToken", err)
	}
	return n > 0, nil
}

// TouchAPIToken records the token's last use (M6-03b R8 calls this at most
// once per minute, not on every request).
func (tx Tx) TouchAPIToken(hash []byte, at time.Time) error {
	_, err := tx.sqlTx.Exec(
		`UPDATE apiTokens SET lastUsedAt = ? WHERE tokenHash = ?`,
		at.Unix(), hash,
	)
	return exc.WrapError("TouchAPIToken", err)
}
