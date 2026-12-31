package database

// Server-to-server grain transfers (M17-08).
//
// A transfer is either outgoing (this server hands out a short-lived bearer
// token that lets another server list and pull the owner's selected grains) or
// incoming (this server pulls selected grains from a remote source). The
// token hash for an outgoing transfer is stored for lookup; an incoming
// transfer stores the remote token sealed under the session key because each
// per-grain download must present it again.

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// ErrNoSuchTransfer is returned when a transfer id or token hash names no row.
var ErrNoSuchTransfer = errors.New("no such transfer")

// Transfer direction values (transfers.direction).
const (
	TransferDirectionOutgoing = "outgoing"
	TransferDirectionIncoming = "incoming"
)

// Transfer status values (transfers.status).
const (
	TransferStatusActive    = "active"
	TransferStatusPending   = "pending"
	TransferStatusRunning   = "running"
	TransferStatusCompleted = "completed"
	TransferStatusFailed    = "failed"
	TransferStatusCancelled = "cancelled"
	TransferStatusExpired   = "expired"
)

// Per-grain status values (transferGrains.status).
const (
	TransferGrainAvailable   = "available"
	TransferGrainPending     = "pending"
	TransferGrainDownloading = "downloading"
	TransferGrainRestoring   = "restoring"
	TransferGrainDone        = "done"
	TransferGrainFailed      = "failed"
	TransferGrainCancelled   = "cancelled"
)

// Transfer is one row of the transfers table. Grains are loaded separately
// with TransferGrains.
type Transfer struct {
	ID          string
	Direction   string
	AccountID   types.AccountID
	TokenHash   []byte
	TokenSealed []byte
	RemoteURL   string
	Status      string
	CreatedAt   time.Time
	ExpiresAt   time.Time
	CompletedAt *time.Time
	CancelledAt *time.Time
	Error       string
}

// Expired reports whether an outgoing token's expiry has passed.
func (t Transfer) Expired(now time.Time) bool {
	return !t.ExpiresAt.After(now)
}

// Active reports whether the transfer is still in progress (an outgoing token
// still usable, or an incoming transfer still being processed).
func (t Transfer) Active() bool {
	return t.Status == TransferStatusActive || t.Status == TransferStatusPending ||
		t.Status == TransferStatusRunning
}

// TransferGrain is one row of transferGrains: a selected grain and, for an
// incoming transfer, its progress. LocalGrainID is filled once the grain has
// been restored here.
type TransferGrain struct {
	TransferID   string
	GrainID      types.GrainID
	Title        string
	AppID        string
	AppVersion   uint32
	PackageID    string
	Size         uint64
	LastUsed     int64
	Status       string
	Reason       string
	LocalGrainID types.GrainID
}

// LiveGrain is a grain the account owns and has not trashed, with the
// package identity and stored disk usage the outgoing transfer list reports.
type LiveGrain struct {
	ID         types.GrainID
	Title      string
	AppID      string
	AppVersion uint32
	PackageID  string
	Size       uint64
}

//nolint:gosec // column lists are SQL identifier constants, not credentials
const transferColumns = `id, direction, accountId, tokenHash, tokenSealed,
	remoteUrl, status, createdAt, expiresAt, completedAt, cancelledAt, "error"`

type transferScanner interface {
	Scan(dest ...any) error
}

func scanTransfer(row transferScanner) (Transfer, error) {
	var (
		t           Transfer
		completedAt sql.NullInt64
		cancelledAt sql.NullInt64
		errMsg      sql.NullString
		createdAt   int64
		expiresAt   int64
	)
	if err := row.Scan(
		&t.ID, &t.Direction, &t.AccountID, &t.TokenHash, &t.TokenSealed,
		&t.RemoteURL, &t.Status, &createdAt, &expiresAt, &completedAt,
		&cancelledAt, &errMsg,
	); err != nil {
		return Transfer{}, err
	}
	t.TokenHash = append([]byte(nil), t.TokenHash...)
	t.TokenSealed = append([]byte(nil), t.TokenSealed...)
	t.CreatedAt = time.Unix(createdAt, 0)
	t.ExpiresAt = time.Unix(expiresAt, 0)
	if completedAt.Valid {
		at := time.Unix(completedAt.Int64, 0)
		t.CompletedAt = &at
	}
	if cancelledAt.Valid {
		at := time.Unix(cancelledAt.Int64, 0)
		t.CancelledAt = &at
	}
	t.Error = errMsg.String
	return t, nil
}

// AddTransfer inserts one transfer row. The caller generates the id and, for
// an outgoing transfer, the token hash; plaintext tokens must never be stored.
func (tx Tx) AddTransfer(t Transfer) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO transfers
			(id, direction, accountId, tokenHash, tokenSealed, remoteUrl,
			 status, createdAt, expiresAt, completedAt, cancelledAt, "error")
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID,
		t.Direction,
		string(t.AccountID),
		nullBytes(t.TokenHash),
		nullBytes(t.TokenSealed),
		t.RemoteURL,
		t.Status,
		t.CreatedAt.Unix(),
		t.ExpiresAt.Unix(),
		unixOrNullPtr(t.CompletedAt),
		unixOrNullPtr(t.CancelledAt),
		nullString(t.Error),
	)
	return exc.WrapError("AddTransfer", err)
}

// AddTransferGrain inserts one selected grain row.
func (tx Tx) AddTransferGrain(g TransferGrain) error {
	_, err := tx.sqlTx.Exec(
		`INSERT INTO transferGrains
			(transferId, grainId, title, appId, appVersion, packageId, size,
			 lastUsed, status, reason, localGrainId)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		g.TransferID,
		string(g.GrainID),
		g.Title,
		g.AppID,
		g.AppVersion,
		g.PackageID,
		g.Size,
		g.LastUsed,
		g.Status,
		g.Reason,
		string(g.LocalGrainID),
	)
	return exc.WrapError("AddTransferGrain", err)
}

// TransferByID returns one transfer row, including terminal ones.
func (tx Tx) TransferByID(id string) (Transfer, error) {
	row := tx.sqlTx.QueryRow(
		`SELECT `+transferColumns+` FROM transfers WHERE id = ?`, id,
	)
	t, err := scanTransfer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Transfer{}, ErrNoSuchTransfer
	}
	if err != nil {
		return Transfer{}, exc.WrapError("TransferByID", err)
	}
	return t, nil
}

// TransferByTokenHash returns the outgoing transfer whose token hash matches.
// Revoked, cancelled, expired and incoming rows are returned as-is; the caller
// checks Status/Expired/Direction.
func (tx Tx) TransferByTokenHash(hash []byte) (Transfer, error) {
	if len(hash) == 0 {
		return Transfer{}, ErrNoSuchTransfer
	}
	row := tx.sqlTx.QueryRow(
		`SELECT `+transferColumns+` FROM transfers
		 WHERE tokenHash = ? AND direction = ?`,
		hash, TransferDirectionOutgoing,
	)
	t, err := scanTransfer(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Transfer{}, ErrNoSuchTransfer
	}
	if err != nil {
		return Transfer{}, exc.WrapError("TransferByTokenHash", err)
	}
	return t, nil
}

// TransferGrainRows lists the selected grains of one transfer in a stable
// order. (Tx.TransferGrains is the account-transfer operation in admin.go.)
func (tx Tx) TransferGrainRows(transferID string) ([]TransferGrain, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT transferId, grainId, title, appId, appVersion, packageId, size,
		        lastUsed, status, reason, localGrainId
		 FROM transferGrains WHERE transferId = ?
		 ORDER BY title, grainId`,
		transferID,
	)
	if err != nil {
		return nil, exc.WrapError("TransferGrains", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []TransferGrain
	for rows.Next() {
		var (
			g          TransferGrain
			appVersion sql.NullInt64
			size       sql.NullInt64
			lastUsed   sql.NullInt64
		)
		if err := rows.Scan(
			&g.TransferID, &g.GrainID, &g.Title, &g.AppID, &appVersion,
			&g.PackageID, &size, &lastUsed, &g.Status, &g.Reason,
			&g.LocalGrainID,
		); err != nil {
			return nil, exc.WrapError("TransferGrains", err)
		}
		g.AppVersion = uint32(appVersion.Int64)
		g.Size = uint64(size.Int64)
		g.LastUsed = lastUsed.Int64
		ret = append(ret, g)
	}
	return ret, exc.WrapError("TransferGrains", rows.Err())
}

// TransfersForAccount lists an account's transfers newest first. Grain rows
// are loaded separately with TransferGrains.
func (tx Tx) TransfersForAccount(accountID types.AccountID) ([]Transfer, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT `+transferColumns+` FROM transfers
		 WHERE accountId = ? ORDER BY createdAt DESC, id DESC`,
		string(accountID),
	)
	if err != nil {
		return nil, exc.WrapError("TransfersForAccount", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Transfer
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return nil, exc.WrapError("TransfersForAccount", err)
		}
		ret = append(ret, t)
	}
	return ret, exc.WrapError("TransfersForAccount", rows.Err())
}

// ActiveIncomingTransfers counts the account's incoming transfers that are
// still pending or running, for the concurrency limit (TRANSFERS_MAX_ACTIVE).
func (tx Tx) ActiveIncomingTransfers(accountID types.AccountID) (int, error) {
	var n int
	err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM transfers
		 WHERE accountId = ? AND direction = ?
		   AND status IN (?, ?)`,
		string(accountID), TransferDirectionIncoming,
		TransferStatusPending, TransferStatusRunning,
	).Scan(&n)
	return n, exc.WrapError("ActiveIncomingTransfers", err)
}

// OwnedLiveGrains lists the account's own grains that are not in the trash,
// with their package identity and stored disk usage.
func (tx Tx) OwnedLiveGrains(accountID types.AccountID) ([]LiveGrain, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT g.id, g.title, p.appId, p.appVersion, g.packageId,
		        COALESCE(g.diskUsed, 0)
		 FROM grains g JOIN packages p ON p.id = g.packageId
		 WHERE g.ownerId = ? AND g.deletedAt IS NULL
		 ORDER BY g.title, g.id`,
		string(accountID),
	)
	if err != nil {
		return nil, exc.WrapError("OwnedLiveGrains", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []LiveGrain
	for rows.Next() {
		var (
			g          LiveGrain
			appID      sql.NullString
			appVersion sql.NullInt64
		)
		if err := rows.Scan(&g.ID, &g.Title, &appID, &appVersion,
			&g.PackageID, &g.Size); err != nil {
			return nil, exc.WrapError("OwnedLiveGrains", err)
		}
		g.AppID = appID.String
		g.AppVersion = uint32(appVersion.Int64)
		ret = append(ret, g)
	}
	return ret, exc.WrapError("OwnedLiveGrains", rows.Err())
}

// TransferActiveCounts counts active transfers server-wide at now: outgoing
// tokens still active and unexpired, and incoming transfers pending or
// running. The admin policy page reports the two counts.
func (tx Tx) TransferActiveCounts(now time.Time) (outgoing, incoming int, err error) {
	err = tx.sqlTx.QueryRow(
		`SELECT
		   COALESCE(SUM(CASE WHEN direction = ? AND status = ? AND expiresAt > ? THEN 1 ELSE 0 END), 0),
		   COALESCE(SUM(CASE WHEN direction = ? AND status IN (?, ?) THEN 1 ELSE 0 END), 0)
		 FROM transfers`,
		TransferDirectionOutgoing, TransferStatusActive, now.Unix(),
		TransferDirectionIncoming, TransferStatusPending, TransferStatusRunning,
	).Scan(&outgoing, &incoming)
	return outgoing, incoming, exc.WrapError("TransferActiveCounts", err)
}

// FailedTransferGrain is one failed per-grain row of any transfer, joined with
// the transfer's direction, remote host and creation time for the admin
// policy page's recent-failures list. It carries no token or token hash.
type FailedTransferGrain struct {
	TransferID string
	Direction  string
	RemoteURL  string
	GrainID    types.GrainID
	Title      string
	Status     string
	Reason     string
	CreatedAt  time.Time
}

// RecentFailedTransferGrains lists failed per-grain rows across all accounts,
// newest transfer first, bounded by limit.
func (tx Tx) RecentFailedTransferGrains(limit int) ([]FailedTransferGrain, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := tx.sqlTx.Query(
		`SELECT t.id, t.direction, t.remoteUrl, tg.grainId, tg.title,
		        tg.status, tg.reason, t.createdAt
		 FROM transferGrains tg JOIN transfers t ON t.id = tg.transferId
		 WHERE tg.status = ?
		 ORDER BY t.createdAt DESC, t.id DESC, tg.title, tg.grainId
		 LIMIT ?`,
		TransferGrainFailed, limit,
	)
	if err != nil {
		return nil, exc.WrapError("RecentFailedTransferGrains", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []FailedTransferGrain
	for rows.Next() {
		var (
			g         FailedTransferGrain
			createdAt int64
		)
		if err := rows.Scan(&g.TransferID, &g.Direction, &g.RemoteURL,
			&g.GrainID, &g.Title, &g.Status, &g.Reason, &createdAt); err != nil {
			return nil, exc.WrapError("RecentFailedTransferGrains", err)
		}
		g.CreatedAt = time.Unix(createdAt, 0)
		ret = append(ret, g)
	}
	return ret, exc.WrapError("RecentFailedTransferGrains", rows.Err())
}

// RecentFailedTransfers lists transfers that finished with status failed,
// newest first, bounded by limit.
func (tx Tx) RecentFailedTransfers(limit int) ([]Transfer, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := tx.sqlTx.Query(
		`SELECT `+transferColumns+` FROM transfers
		 WHERE status = ?
		 ORDER BY COALESCE(completedAt, createdAt) DESC, id DESC
		 LIMIT ?`,
		TransferStatusFailed, limit,
	)
	if err != nil {
		return nil, exc.WrapError("RecentFailedTransfers", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []Transfer
	for rows.Next() {
		tr, err := scanTransfer(rows)
		if err != nil {
			return nil, exc.WrapError("RecentFailedTransfers", err)
		}
		ret = append(ret, tr)
	}
	return ret, exc.WrapError("RecentFailedTransfers", rows.Err())
}

// ReopenTransferForRetry moves a finished incoming transfer back to pending so
// its failed grains can be pulled again. It reports whether a row changed; a
// cancelled, active or unknown transfer yields (false, nil).
func (tx Tx) ReopenTransferForRetry(id string) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE transfers SET status = ?, completedAt = NULL, "error" = NULL
		 WHERE id = ? AND direction = ? AND status IN (?, ?)`,
		TransferStatusPending, id, TransferDirectionIncoming,
		TransferStatusCompleted, TransferStatusFailed,
	)
	if err != nil {
		return false, exc.WrapError("ReopenTransferForRetry", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("ReopenTransferForRetry", err)
	}
	return n > 0, nil
}

// ResetFailedTransferGrainForRetry marks one failed grain row of a transfer
// pending again with a cleared reason and local grain id. It reports whether
// the row was failed (and therefore reset).
func (tx Tx) ResetFailedTransferGrainForRetry(
	transferID string,
	grainID types.GrainID,
) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE transferGrains SET status = ?, reason = '', localGrainId = ''
		 WHERE transferId = ? AND grainId = ? AND status = ?`,
		TransferGrainPending, transferID, string(grainID), TransferGrainFailed,
	)
	if err != nil {
		return false, exc.WrapError("ResetFailedTransferGrainForRetry", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("ResetFailedTransferGrainForRetry", err)
	}
	return n > 0, nil
}

// SetTransferGrainStatus updates one grain's progress row.
func (tx Tx) SetTransferGrainStatus(
	transferID string,
	grainID types.GrainID,
	status, reason string,
	localGrainID types.GrainID,
) error {
	_, err := tx.sqlTx.Exec(
		`UPDATE transferGrains
		 SET status = ?, reason = ?, localGrainId = ?
		 WHERE transferId = ? AND grainId = ?`,
		status, reason, string(localGrainID), transferID, string(grainID),
	)
	return exc.WrapError("SetTransferGrainStatus", err)
}

// MarkTransferRunning moves a pending incoming transfer (or a duplicate call on
// a running one) to running.
func (tx Tx) MarkTransferRunning(id string) error {
	_, err := tx.sqlTx.Exec(
		`UPDATE transfers SET status = ?
		 WHERE id = ? AND status IN (?, ?)`,
		TransferStatusRunning, id, TransferStatusPending, TransferStatusRunning,
	)
	return exc.WrapError("MarkTransferRunning", err)
}

// CancelTransfer marks an active/running transfer cancelled and records when.
// It reports whether a row changed; an already finished transfer yields
// (false, nil), so cancellation is idempotent.
func (tx Tx) CancelTransfer(id string, now time.Time) (bool, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE transfers SET status = ?, cancelledAt = ?, "error" = NULL
		 WHERE id = ? AND status IN (?, ?, ?)`,
		TransferStatusCancelled, now.Unix(), id,
		TransferStatusActive, TransferStatusPending, TransferStatusRunning,
	)
	if err != nil {
		return false, exc.WrapError("CancelTransfer", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, exc.WrapError("CancelTransfer", err)
	}
	return n > 0, nil
}

// CancelPendingTransferGrains marks the transfer's not-yet-started grain rows
// cancelled; a grain already downloading is stopped by the worker itself.
func (tx Tx) CancelPendingTransferGrains(transferID string) error {
	_, err := tx.sqlTx.Exec(
		`UPDATE transferGrains SET status = ?, reason = ?
		 WHERE transferId = ? AND status = ?`,
		TransferGrainCancelled, "transfer cancelled",
		transferID, TransferGrainPending,
	)
	return exc.WrapError("CancelPendingTransferGrains", err)
}

// FinishTransfer records a transfer's terminal status and completion time. A
// transfer already marked cancelled stays cancelled (the cancel endpoint is
// authoritative), so a finishing worker cannot overwrite it.
func (tx Tx) FinishTransfer(id, status, errMsg string, now time.Time) error {
	_, err := tx.sqlTx.Exec(
		`UPDATE transfers SET status = ?, completedAt = ?, "error" = ?
		 WHERE id = ? AND status != ?`,
		status, now.Unix(), nullString(errMsg), id, TransferStatusCancelled,
	)
	return exc.WrapError("FinishTransfer", err)
}

// ExpireOutgoingTransfers marks every outgoing token past its expiry expired.
func (tx Tx) ExpireOutgoingTransfers(now time.Time) (int64, error) {
	res, err := tx.sqlTx.Exec(
		`UPDATE transfers SET status = ?, completedAt = ?
		 WHERE direction = ? AND status = ? AND expiresAt <= ?`,
		TransferStatusExpired, now.Unix(),
		TransferDirectionOutgoing, TransferStatusActive, now.Unix(),
	)
	if err != nil {
		return 0, exc.WrapError("ExpireOutgoingTransfers", err)
	}
	n, err := res.RowsAffected()
	return n, exc.WrapError("ExpireOutgoingTransfers", err)
}

// DeleteFinishedTransfersBeforeBatch deletes at most limit terminal transfers
// older than cutoff (by completion/cancellation time, else creation time),
// with their transferGrains rows (M18-02). Active transfers are never deleted.
// It returns the number of transfer rows removed. A limit <= 0 deletes
// nothing.
func (tx Tx) DeleteFinishedTransfersBeforeBatch(cutoff time.Time, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	const terminal = `status IN ('completed', 'failed', 'cancelled', 'expired')
		AND COALESCE(completedAt, cancelledAt, createdAt) < ?`
	rows, err := tx.sqlTx.Query(
		`SELECT id FROM transfers WHERE `+terminal+` LIMIT ?`,
		cutoff.Unix(), limit,
	)
	if err != nil {
		return 0, exc.WrapError("DeleteFinishedTransfersBeforeBatch: ids", err)
	}
	var ids []any
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, exc.WrapError("DeleteFinishedTransfersBeforeBatch: ids", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, exc.WrapError("DeleteFinishedTransfersBeforeBatch: ids", err)
	}
	if err := rows.Close(); err != nil {
		return 0, exc.WrapError("DeleteFinishedTransfersBeforeBatch: ids", err)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	placeholders := strings.Repeat("?,", len(ids)-1) + "?"
	args := append([]any{}, ids...)
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM transferGrains WHERE transferId IN (`+placeholders+`)`,
		args...,
	); err != nil {
		return 0, exc.WrapError("DeleteFinishedTransfersBeforeBatch: grains", err)
	}
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM transfers WHERE id IN (`+placeholders+`)`,
		append([]any{}, ids...)...,
	); err != nil {
		return 0, exc.WrapError("DeleteFinishedTransfersBeforeBatch", err)
	}
	return int64(len(ids)), nil
}

// DeleteFinishedTransfersBefore deletes all terminal transfers older than
// cutoff (by completion/cancellation time, else creation time), with their
// grain rows, in one unbounded transaction. Kept for callers and tests that
// want one shot; periodic maintenance uses DeleteFinishedTransfersBeforeBatch
// instead (M18-02).
func (tx Tx) DeleteFinishedTransfersBefore(cutoff time.Time) (int64, error) {
	const terminal = `status IN ('completed', 'failed', 'cancelled', 'expired')
		AND COALESCE(completedAt, cancelledAt, createdAt) < ?`
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM transferGrains WHERE transferId IN
			(SELECT id FROM transfers WHERE `+terminal+`)`,
		cutoff.Unix(),
	); err != nil {
		return 0, exc.WrapError("DeleteFinishedTransfersBefore: grains", err)
	}
	res, err := tx.sqlTx.Exec(
		`DELETE FROM transfers WHERE `+terminal, cutoff.Unix(),
	)
	if err != nil {
		return 0, exc.WrapError("DeleteFinishedTransfersBefore", err)
	}
	n, err := res.RowsAffected()
	return n, exc.WrapError("DeleteFinishedTransfersBefore", err)
}
