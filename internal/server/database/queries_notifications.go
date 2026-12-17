package database

// This file contains SQL query wrappers for queries_notifications.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// OngoingNotification is one row of the ongoingNotifications table (M4-06b):
// a notification an app registered through stayAwake, plus the grain title so
// the shell can label it without a keyring sync.
type OngoingNotification struct {
	ID string
	// AccountID is who may dismiss the notification (the grain owner; see
	// M4-06b's Implementation notes). It is filled on insert and left empty
	// by the listing, which is already scoped to one account.
	AccountID  types.AccountID
	GrainID    types.GrainID
	GrainTitle string
	Caption    string
	CreatedAt  time.Time
}

// InsertOngoingNotification records one registered stayAwake notification. The
// row is keyed by the stay-awake registry's handle id, which is what
// ExternalApi.dismissNotification takes.
func (tx Tx) InsertOngoingNotification(n OngoingNotification) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO ongoingNotifications (id, grainId, accountId, caption, createdAt)
		VALUES (?, ?, ?, ?, ?)`,
		n.ID,
		n.GrainID,
		n.AccountID,
		n.Caption,
		n.CreatedAt.Unix(),
	)
	if err != nil {
		return exc.WrapError("InsertOngoingNotification", err)
	}
	return nil
}

// OngoingNotificationsForAccount lists the account's live notifications,
// oldest first, with the grain title. A notification whose grain was deleted
// cannot join and is omitted, so the shell never offers a dead dismiss.
func (tx Tx) OngoingNotificationsForAccount(accountID types.AccountID) ([]OngoingNotification, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT n.id, n.grainId, grains.title, n.caption, n.createdAt
		FROM ongoingNotifications n
		JOIN grains ON grains.id = n.grainId
		WHERE n.accountId = ? AND grains.deletedAt IS NULL
		ORDER BY n.createdAt ASC, n.id ASC`,
		accountID,
	)
	if err != nil {
		return nil, exc.WrapError("OngoingNotificationsForAccount", err)
	}
	defer func() { _ = rows.Close() }()
	var out []OngoingNotification
	for rows.Next() {
		var (
			n         OngoingNotification
			createdAt int64
		)
		if err := rows.Scan(&n.ID, &n.GrainID, &n.GrainTitle, &n.Caption, &createdAt); err != nil {
			return nil, exc.WrapError("OngoingNotificationsForAccount: scan", err)
		}
		n.CreatedAt = time.Unix(createdAt, 0)
		out = append(out, n)
	}
	return out, exc.WrapError("OngoingNotificationsForAccount: rows", rows.Err())
}

// DeleteOngoingNotification removes one notification owned by accountID and
// reports whether a row went. Scoping by account makes a guessed id another
// account's notification a no-op rather than a dismissal.
func (tx Tx) DeleteOngoingNotification(accountID types.AccountID, id string) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM ongoingNotifications WHERE id = ? AND accountId = ?`,
		id, accountID,
	)
	if err != nil {
		return false, exc.WrapError("DeleteOngoingNotification", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("DeleteOngoingNotification: rows affected", err)
	}
	return n > 0, nil
}

// DeleteOngoingNotificationByID removes a notification without an owner check.
// The stay-awake registry calls it when the app cancels, drops its handle, or
// the safety expiry fires: those paths already know the row is gone from the
// live registry, so there is nothing to authorize.
func (tx Tx) DeleteOngoingNotificationByID(id string) error {
	_, err := tx.sqlTx.Exec(`DELETE FROM ongoingNotifications WHERE id = ?`, id)
	return exc.WrapError("DeleteOngoingNotificationByID", err)
}

// DeleteAllOngoingNotifications clears the table. The server calls it at
// startup: the app capabilities these rows refer to died with the previous
// process, so a notification must not reappear until the app calls stayAwake
// again (M4-06b R6).
func (tx Tx) DeleteAllOngoingNotifications() error {
	_, err := tx.sqlTx.Exec(`DELETE FROM ongoingNotifications`)
	return exc.WrapError("DeleteAllOngoingNotifications", err)
}
