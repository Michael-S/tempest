package database

// This file contains SQL query wrappers for queries_keyring.go.
// It was split out of queries.go; SQL text and behavior are unchanged.

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"capnproto.org/go/capnp/v3/packed"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/internal/capnp/system"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
	"zenhack.net/go/util/exn"
)

type UiViewInfo struct {
	Grain       GrainInfo
	Permissions []bool
}

// Represent's an account's keyring.
type Keyring struct {
	tx Tx
	id types.AccountID
}

func (tx Tx) AccountKeyring(id types.AccountID) Keyring {
	return Keyring{
		tx: tx,
		id: id,
	}
}

func (kr Keyring) AttachGrain(grainID types.GrainID, permissions []bool) error {
	// Attaching the same grain to the same account twice is not an error: it
	// is what happens when a share link is opened twice, or when attach()
	// follows a sync(). The keyring keeps one row per (id, accountId)
	// (schema.go), so on a second attach we union the permission sets into
	// the existing row instead of inserting a duplicate.
	var (
		hash     [sha256.Size]byte
		existing string
	)
	var hashBytes []byte
	err := kr.tx.sqlTx.QueryRow(
		`SELECT sha256, appPermissions
		FROM keyringEntries
		WHERE id = ? AND accountId = ?`,
		grainID, kr.id,
	).Scan(&hashBytes, &existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// First attach: mint the sturdyRef that makes the grant live. We
		// reuse it for the lifetime of the row (see below), so a second
		// attach never leaks a ref.
		hash, err = kr.tx.SaveSturdyRef(
			SturdyRefKey{
				Token:     tokenutil.GenToken(),
				OwnerType: "userkeyring",
				Owner:     kr.id,
			},
			SturdyRefValue{
				Expires: time.Unix(math.MaxInt64, 0), // never
				GrainID: grainID,
			},
		)
		if err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		// Reuse the existing grant's sturdyRef: minting a new one would
		// leave the old ref orphaned in sturdyRefs.
		if len(hashBytes) != len(hash) {
			return fmt.Errorf("AttachGrain: bad sha256 length %d", len(hashBytes))
		}
		copy(hash[:], hashBytes)
		old, perr := parsePermissions(existing)
		if perr != nil {
			return perr
		}
		permissions = unionPermissions(old, permissions)
	}
	now := time.Now().Unix()
	_, err = kr.tx.sqlTx.Exec(
		`INSERT INTO keyringEntries
			(id, accountId, sha256, appPermissions, grainId, objectId,
			 viewTitle, isRoot, createdAt, updatedAt)
		VALUES (?, ?, ?, ?, ?, NULL, '', 1, ?, ?)
		ON CONFLICT(id, accountId) DO UPDATE SET
			appPermissions = excluded.appPermissions,
			grainId = excluded.grainId,
			objectId = NULL,
			isRoot = 1,
			updatedAt = excluded.updatedAt
	`, grainID, kr.id, hash[:], fmtPermissions(permissions), grainID, now, now)
	return err
}

// ErrCannotRemoveRootView is returned by Keyring.RemoveView when the entry
// names the grain's root view. Removing that entry would detach the whole
// grain from the account's list; that is what the trash is for (M1-02a), and
// SessionContext.close must not be a back door to it.
var ErrCannotRemoveRootView = errors.New("cannot remove a grain's root view from the keyring")

// viewEntryID derives the keyring entry id for a non-root view. It is a
// function of (account, grain, object id) so that opening the same view twice
// lands on the same row instead of growing the keyring. 22 base64url
// characters is the width the schema uses for keyring ids.
func viewEntryID(accountID types.AccountID, grainID types.GrainID, objectID []byte) types.ViewID {
	sum := sha256.Sum256(viewEntryToken(accountID, grainID, objectID))
	return types.ViewID(base64.RawURLEncoding.EncodeToString(sum[:])[:22])
}

// viewEntryToken derives the sturdyRef token for a non-root view. Like the
// entry id it is stable for a given (account, grain, object); unlike a grain
// grant it is never presented by anyone, because userkeyring refs are reached
// through keyringEntries and not by token. So a derived value is enough, and
// SaveSturdyRef still stores only its sha256.
func viewEntryToken(accountID types.AccountID, grainID types.GrainID, objectID []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("tempest:openView\x00")
	buf.WriteString(string(accountID))
	buf.WriteByte(0)
	buf.WriteString(string(grainID))
	buf.WriteByte(0)
	buf.Write(objectID)
	return buf.Bytes()
}

// AddView attaches a non-root view to the account's keyring: a capability the
// grain saved with AppPersistent.save (M4-03a), named by its canonical object
// id. This is the "open this document in a new tab" entry behind
// SessionContext.openView (M4-02b); the returned id is what
// Keyring.RemoveView deletes.
//
// It is idempotent. The entry id and the sturdyRef token are derived from
// (account, grain, objectId), so a second open of the same view reuses the
// existing row (and ref) and unions the permission bits, exactly as
// AttachGrain does for a grain.
func (kr Keyring) AddView(
	grainID types.GrainID,
	objectID capnp.Struct,
	permissions []bool,
) (types.ViewID, error) {
	if !objectID.IsValid() {
		return "", errors.New("AddView: invalid object id")
	}
	oid, err := encodeCapnp(objectID)
	if err != nil {
		return "", exc.WrapError("AddView", err)
	}
	token := viewEntryToken(kr.id, grainID, oid)
	id := viewEntryID(kr.id, grainID, oid)
	sum := sha256.Sum256(token)

	// Does the ref already exist? A repeated openView must not mint a second
	// sturdyRef, and SaveSturdyRef would fail on the primary key anyway.
	var (
		hash     [sha256.Size]byte
		existing []byte
	)
	err = kr.tx.sqlTx.QueryRow(
		`SELECT sha256 FROM sturdyRefs WHERE sha256 = ?`, sum[:],
	).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var saved [sha256.Size]byte
		saved, err = kr.tx.SaveSturdyRef(
			SturdyRefKey{
				Token:     token,
				OwnerType: "userkeyring",
				Owner:     kr.id,
			},
			SturdyRefValue{
				Expires:  time.Unix(math.MaxInt64, 0), // never
				GrainID:  grainID,
				ObjectID: objectID,
			},
		)
		if err != nil {
			return "", err
		}
		hash = saved
	case err != nil:
		return "", exc.WrapError("AddView: finding sturdyRef", err)
	default:
		if len(existing) != len(hash) {
			return "", fmt.Errorf("AddView: bad sha256 length %d", len(existing))
		}
		copy(hash[:], existing)
	}

	// Union with any permission set a previous open of the same view stored,
	// so re-opening after the app gained permissions never narrows the row.
	var oldPerm string
	err = kr.tx.sqlTx.QueryRow(
		`SELECT appPermissions FROM keyringEntries WHERE id = ? AND accountId = ?`,
		id, kr.id,
	).Scan(&oldPerm)
	switch {
	case err == nil:
		old, perr := parsePermissions(oldPerm)
		if perr != nil {
			return "", perr
		}
		permissions = unionPermissions(old, permissions)
	case !errors.Is(err, sql.ErrNoRows):
		return "", exc.WrapError("AddView: reading existing entry", err)
	}

	now := time.Now().Unix()
	_, err = kr.tx.sqlTx.Exec(
		`INSERT INTO keyringEntries
			(id, accountId, sha256, appPermissions, grainId, objectId,
			 viewTitle, isRoot, createdAt, updatedAt)
		VALUES (?, ?, ?, ?, ?, ?, '', 0, ?, ?)
		ON CONFLICT(id, accountId) DO UPDATE SET
			sha256 = excluded.sha256,
			appPermissions = excluded.appPermissions,
			grainId = excluded.grainId,
			objectId = excluded.objectId,
			isRoot = 0,
			updatedAt = excluded.updatedAt
	`, id, kr.id, hash[:], fmtPermissions(permissions), grainID, oid, now, now)
	if err != nil {
		return "", exc.WrapError("AddView: inserting entry", err)
	}
	return id, nil
}

// RemoveView deletes a non-root view from the account's keyring and the
// sturdyRef that existed only for it. It is idempotent: removing a view that
// is already gone is not an error.
//
// The grain's root view cannot be removed this way (ErrCannotRemoveRootView):
// it is the grain's presence in the list, and trashing is how it goes away.
func (kr Keyring) RemoveView(id types.ViewID) error {
	var (
		hash []byte
		oid  []byte
	)
	err := kr.tx.sqlTx.QueryRow(
		`SELECT keyringEntries.sha256, sturdyRefs.objectId
		FROM keyringEntries
			JOIN sturdyRefs ON sturdyRefs.sha256 = keyringEntries.sha256
		WHERE keyringEntries.id = ? AND keyringEntries.accountId = ?`,
		id, kr.id,
	).Scan(&hash, &oid)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return exc.WrapError("RemoveView", err)
	}
	if len(oid) == 0 {
		return ErrCannotRemoveRootView
	}
	if _, err := kr.tx.sqlTx.Exec(
		`DELETE FROM keyringEntries WHERE id = ? AND accountId = ?`,
		id, kr.id,
	); err != nil {
		return exc.WrapError("RemoveView: keyringEntries", err)
	}
	if _, err := kr.tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE sha256 = ? AND ownerType = 'userkeyring' AND owner = ?`,
		hash, kr.id,
	); err != nil {
		return exc.WrapError("RemoveView: sturdyRefs", err)
	}
	return nil
}

// ErrNoSuchView is returned by Keyring.RenameView when the account has no
// keyring entry with the given view id.
var ErrNoSuchView = errors.New("no such keyring view")

// ErrCannotRenameRootView is returned by Keyring.RenameView when the entry
// names the grain's root view. The root row's title is the grain title; rename
// the grain instead.
var ErrCannotRenameRootView = errors.New("cannot rename a grain's root view in the keyring")

// KeyringView is one entry in an account's keyring (M17-17): either the grain's
// root view (the row AddGrain/AttachGrain creates, keyed by the grain id, with
// a NULL object id) or a non-root saved view another account/offer opened.
// Title falls back to the grain title when the row has no own viewTitle; the
// non-root listing Views() returns only the saved views, while ViewsForAccount
// returns roots and saved views together.
type KeyringView struct {
	ID          types.ViewID
	GrainID     types.GrainID
	AccountID   types.AccountID
	GrainOwner  types.AccountID
	ObjectID    capnp.Struct
	Title       string
	Permissions []bool
	IsRoot      bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// keyringViewFilter narrows listViews. The zero value lists every view for
// the account whose grain is live or trashed.
type keyringViewFilter struct {
	viewID      types.ViewID
	grainID     types.GrainID
	rootMode    int // 0 = all, 1 = root only, 2 = non-root only
	deletedMode int // 0 = any, 1 = live only, 2 = trashed only
}

// listViews is the one SQL query behind Views, ViewsForAccount, ViewsForGrain,
// View and AllUiViews. The sturdyRef remains authoritative for grainId,
// objectId and the root marker (a NULL objectId is the grain's root UiView);
// the keyringEntries columns added by migration 25 are preferred where set,
// and the join keeps rows written by older code or tests readable.
func (kr Keyring) listViews(f keyringViewFilter) ([]KeyringView, error) {
	query := `
		SELECT
			keyringEntries.id,
			COALESCE(keyringEntries.grainId, sturdyRefs.grainId),
			keyringEntries.accountId,
			grains.ownerId,
			sturdyRefs.objectId,
			COALESCE(NULLIF(keyringEntries.viewTitle, ''), grains.title),
			keyringEntries.appPermissions,
			CASE WHEN sturdyRefs.objectId IS NULL THEN 1 ELSE 0 END,
			keyringEntries.createdAt,
			sturdyRefs.createdAt,
			keyringEntries.updatedAt
		FROM keyringEntries
			JOIN sturdyRefs ON sturdyRefs.sha256 = keyringEntries.sha256
			JOIN grains ON grains.id = sturdyRefs.grainId
		WHERE keyringEntries.accountId = ?
			AND sturdyRefs.ownerType = 'userkeyring'
			AND sturdyRefs.grainId IS NOT NULL
			AND sturdyRefs.expires > ?`
	args := []any{kr.id, time.Now().Unix()}
	if f.viewID != "" {
		query += ` AND keyringEntries.id = ?`
		args = append(args, f.viewID)
	}
	if f.grainID != "" {
		query += ` AND sturdyRefs.grainId = ?`
		args = append(args, f.grainID)
	}
	switch f.rootMode {
	case 1:
		query += ` AND sturdyRefs.objectId IS NULL`
	case 2:
		query += ` AND sturdyRefs.objectId IS NOT NULL`
	}
	switch f.deletedMode {
	case 1:
		query += ` AND grains.deletedAt IS NULL`
	case 2:
		query += ` AND grains.deletedAt IS NOT NULL`
	}
	query += ` ORDER BY grains.id, CASE WHEN sturdyRefs.objectId IS NULL THEN 0 ELSE 1 END, keyringEntries.id`

	rows, err := kr.tx.sqlTx.Query(query, args...)
	if err != nil {
		return nil, exc.WrapError("listViews", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []KeyringView
	for rows.Next() {
		var (
			id, grainID, accountID, owner string
			oid                           []byte
			title, perm                   string
			isRoot                        int
			createdAt, refCreatedAt       sql.NullInt64
			updatedAt                     sql.NullInt64
		)
		if err := rows.Scan(
			&id, &grainID, &accountID, &owner, &oid, &title, &perm,
			&isRoot, &createdAt, &refCreatedAt, &updatedAt,
		); err != nil {
			return nil, exc.WrapError("listViews", err)
		}
		bits, err := parsePermissions(perm)
		if err != nil {
			return nil, err
		}
		view := KeyringView{
			ID:          types.ViewID(id),
			GrainID:     types.GrainID(grainID),
			AccountID:   types.AccountID(accountID),
			GrainOwner:  types.AccountID(owner),
			Title:       title,
			Permissions: bits,
			IsRoot:      isRoot != 0,
		}
		if len(oid) > 0 {
			view.ObjectID, err = decodeCapnp[capnp.Struct](oid)
			if err != nil {
				return nil, exc.WrapError("listViews", err)
			}
		}
		if createdAt.Valid {
			view.CreatedAt = time.Unix(createdAt.Int64, 0)
		} else if refCreatedAt.Valid {
			view.CreatedAt = time.Unix(refCreatedAt.Int64, 0)
		}
		if updatedAt.Valid {
			view.UpdatedAt = time.Unix(updatedAt.Int64, 0)
		} else if refCreatedAt.Valid {
			view.UpdatedAt = time.Unix(refCreatedAt.Int64, 0)
		}
		ret = append(ret, view)
	}
	return ret, exc.WrapError("listViews", rows.Err())
}

// Views returns the account's non-root keyring entries. It is the listing
// counterpart of AddView and keeps its original contract; ViewsForAccount
// returns the root rows too.
func (kr Keyring) Views() ([]KeyringView, error) {
	return kr.listViews(keyringViewFilter{rootMode: 2})
}

// ViewsForAccount returns every keyring entry of the account, root rows and
// non-root saved views alike, for live grains. This is the per-view listing
// M17-18's shell bridge builds on; AllUiViews remains the one-row-per-grain
// root summary for the existing grain list.
func (kr Keyring) ViewsForAccount() ([]KeyringView, error) {
	return kr.listViews(keyringViewFilter{deletedMode: 1})
}

// ViewsForGrain returns the account's keyring entries for one live grain: its
// root row (when the account holds one) and every saved view the account
// opened on it. A grain shared only through a named grant has no keyring row
// here; grants are not views (AllUiViews still reports the grain through its
// grant merge).
func (kr Keyring) ViewsForGrain(grainID types.GrainID) ([]KeyringView, error) {
	return kr.listViews(keyringViewFilter{grainID: grainID, deletedMode: 1})
}

// View resolves one keyring entry by id for this account. The returned view
// carries the grain's owner (GrainOwner) and the stored permission set, so
// callers do not need a second query to authorize a view action. Found is
// false for an unknown id, another account's entry, or a trashed grain.
func (kr Keyring) View(id types.ViewID) (KeyringView, bool, error) {
	views, err := kr.listViews(keyringViewFilter{viewID: id, deletedMode: 1})
	if err != nil {
		return KeyringView{}, false, err
	}
	if len(views) == 0 {
		return KeyringView{}, false, nil
	}
	return views[0], true, nil
}

// RenameView sets a non-root view's own title. The root row is refused
// (ErrCannotRenameRootView): its title is the grain title, renamed through
// RenameGrain. Unknown ids and another account's entries are refused with
// ErrNoSuchView, never silently treated as this account's row.
func (kr Keyring) RenameView(id types.ViewID, title string) error {
	var oid []byte
	err := kr.tx.sqlTx.QueryRow(
		`SELECT sturdyRefs.objectId
		FROM keyringEntries
			JOIN sturdyRefs ON sturdyRefs.sha256 = keyringEntries.sha256
		WHERE keyringEntries.id = ? AND keyringEntries.accountId = ?`,
		id, kr.id,
	).Scan(&oid)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoSuchView
	}
	if err != nil {
		return exc.WrapError("RenameView", err)
	}
	if len(oid) == 0 {
		return ErrCannotRenameRootView
	}
	_, err = kr.tx.sqlTx.Exec(
		`UPDATE keyringEntries
		SET viewTitle = ?, updatedAt = ?
		WHERE id = ? AND accountId = ?`,
		title, time.Now().Unix(), id, kr.id,
	)
	return exc.WrapError("RenameView", err)
}

func (tx Tx) NewSharingToken(
	grainID types.GrainID,
	perms []bool,
	note string,
	expires time.Time,
) (string, error) {
	if expires.IsZero() {
		expires = time.Unix(math.MaxInt64, 0) // never
	}
	return exn.Try(func(throw exn.Thrower) string {
		token := tokenutil.Gen128Base64()

		_, seg := capnp.NewMultiSegmentMessage(nil)
		oid, err := system.NewRootSystemObjectId(seg)
		throw(err)
		oid.SetSharingToken()
		st := oid.SharingToken()
		throw(st.SetGrainId(string(grainID)))
		throw(st.SetNote(note))
		dstPerms, err := st.NewPermissions(int32(len(perms)))
		throw(err)
		for i, p := range perms {
			dstPerms.Set(i, p)
		}

		_, err = tx.SaveSturdyRef(
			SturdyRefKey{
				Token:     []byte(token),
				OwnerType: "external-api",
			},
			SturdyRefValue{
				Expires:  expires,
				ObjectID: capnp.Struct(oid),
			},
		)
		err = exc.WrapError("saving sturdyRef", err)
		throw(err)
		return token
	})
}

// SharingTokenInfo describes an outstanding sharing token for a grain.
//
// The token itself is not stored (only its sha256, by design -- see
// schema.go), so ID is the sha256 hash of the token. It identifies the entry
// for listing and revocation, but the sharing URL itself can never be
// reconstructed: it is shown once, when the token is created.
type SharingTokenInfo struct {
	ID          []byte
	Note        string
	Permissions []bool
	CreatedAt   time.Time
}

// SharingTokensForGrain returns the live ('external-api') sharing tokens that
// point at the given grain. Expired tokens are excluded, matching the filter
// in RestoreSturdyRef, so a listed token is one a recipient can still redeem.
func (tx Tx) SharingTokensForGrain(grainID types.GrainID) ([]SharingTokenInfo, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT sha256, objectId, createdAt
		FROM sturdyRefs
		WHERE
			ownerType = 'external-api'
			AND expires > ?
		`,
		time.Now().Unix(),
	)
	if err != nil {
		return nil, exc.WrapError("SharingTokensForGrain", err)
	}
	defer func() { _ = rows.Close() }()

	var ret []SharingTokenInfo
	for rows.Next() {
		var (
			id        []byte
			objectID  []byte
			createdAt sql.NullInt64
		)
		if err := rows.Scan(&id, &objectID, &createdAt); err != nil {
			return nil, err
		}
		if len(objectID) == 0 {
			continue
		}
		oid, err := decodeCapnp[system.SystemObjectId](objectID)
		if err != nil {
			// A malformed or future object type must not make the listing
			// fail; skip it.
			continue
		}
		if oid.Which() != system.SystemObjectId_Which_sharingToken {
			continue
		}
		st := oid.SharingToken()
		idText, err := st.GrainId()
		if err != nil || types.GrainID(idText) != grainID {
			continue
		}
		note, err := st.Note()
		if err != nil {
			return nil, err
		}
		permList, err := st.Permissions()
		if err != nil {
			return nil, err
		}
		perms := make([]bool, permList.Len())
		for i := range perms {
			perms[i] = permList.At(i)
		}
		info := SharingTokenInfo{
			ID:          append([]byte(nil), id...),
			Note:        note,
			Permissions: perms,
		}
		if createdAt.Valid {
			info.CreatedAt = time.Unix(createdAt.Int64, 0)
		}
		ret = append(ret, info)
	}
	// Newest first; entries with an unknown creation time sort last.
	sort.SliceStable(ret, func(i, j int) bool {
		return ret[i].CreatedAt.After(ret[j].CreatedAt)
	})
	return ret, rows.Err()
}

// RevokeSharingToken deletes the sharing token with the given sha256 handle
// (see SharingTokenInfo.ID). It is idempotent: revoking an unknown or
// already-revoked token is not an error.
//
// Only 'external-api' refs are removed; a recipient's keyring entry (which
// has its own 'userkeyring' ref) is unaffected. Removing an existing grant is
// a separate action (M2-04).
func (tx Tx) RevokeSharingToken(id []byte) error {
	_, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE sha256 = ? AND ownerType = 'external-api'`,
		id,
	)
	return exc.WrapError("RevokeSharingToken", err)
}

// AllUiViews returns all the live UiViews in the keyring.
func (kr Keyring) AllUiViews() ([]UiViewInfo, error) {
	return kr.allUiViews(false)
}

// AllTrashedViews returns the UiViews in the keyring whose grain has been
// moved to the trash. It is the counterpart of AllUiViews for the trash view;
// a grain appears in exactly one of the two.
func (kr Keyring) AllTrashedViews() ([]UiViewInfo, error) {
	return kr.allUiViews(true)
}

func (kr Keyring) allUiViews(trashed bool) ([]UiViewInfo, error) {
	deletedMode := 1
	if trashed {
		deletedMode = 2
	}
	// Root rows only: one grain's saved views are separate keyring entries
	// (M17-17) and must not duplicate the grain in this root summary. Named
	// grants are merged by grain id with their permission sets unioned, so a
	// grain reachable both ways appears once.
	views, err := kr.listViews(keyringViewFilter{rootMode: 1, deletedMode: deletedMode})
	if err != nil {
		return nil, exc.WrapError("AccountUIViews", err)
	}
	var ret []UiViewInfo
	index := make(map[types.GrainID]int)

	add := func(id types.GrainID, title, owner string, bits []bool) {
		if i, ok := index[id]; ok {
			ret[i].Permissions = unionPermissions(ret[i].Permissions, bits)
			return
		}
		index[id] = len(ret)
		ret = append(ret, UiViewInfo{
			Grain: GrainInfo{
				ID:    id,
				Title: title,
				Owner: owner,
			},
			Permissions: bits,
		})
	}

	for _, view := range views {
		add(view.GrainID, view.Title, string(view.GrainOwner), view.Permissions)
	}

	// Filters are one of the named combinations above, never user input.
	deletedAtPredicate := "grains.deletedAt IS NULL"
	if trashed {
		deletedAtPredicate = "grains.deletedAt IS NOT NULL"
	}
	// Named grants: no sturdyRef and no expiry. deletedAtPredicate is reused
	// verbatim; grants have no expiry of their own.
	grantRows, err := kr.tx.sqlTx.Query(
		`SELECT
			grains.id,
			grains.title,
			grains.ownerId,
			grants.appPermissions
		FROM
			grains, grants
		WHERE
			grants.grainId = grains.id
			AND grants.granteeId = ?
			AND `+deletedAtPredicate+`
		`,
		kr.id,
	)
	if err != nil {
		return nil, exc.WrapError("AccountUIViews", err)
	}
	defer func() { _ = grantRows.Close() }()
	for grantRows.Next() {
		var (
			id, title, owner, perm string
		)
		if err := grantRows.Scan(&id, &title, &owner, &perm); err != nil {
			return nil, err
		}
		bits, err := parsePermissions(perm)
		if err != nil {
			return nil, err
		}
		add(types.GrainID(id), title, owner, bits)
	}
	if err := grantRows.Err(); err != nil {
		return nil, exc.WrapError("AccountUIViews", err)
	}
	return ret, nil
}

// GrainKeyringAccountIDs returns the accounts that hold a live keyring entry
// for the grain's root view, ordered by account id. The owner's entry is
// created together with the grain (AddGrain), so the owner is always included.
//
// This is the account list a backup records: accounts that were shared the
// grain, not just its owner.
func (tx Tx) GrainKeyringAccountIDs(grainID types.GrainID) ([]types.AccountID, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT DISTINCT keyringEntries.accountId
		FROM keyringEntries
		JOIN sturdyRefs ON sturdyRefs.sha256 = keyringEntries.sha256
		WHERE sturdyRefs.grainId = ?
			AND sturdyRefs.objectId IS NULL
			AND sturdyRefs.ownerType = 'userkeyring'
			AND sturdyRefs.expires > ?
		ORDER BY keyringEntries.accountId`,
		grainID,
		time.Now().Unix(),
	)
	if err != nil {
		return nil, exc.WrapError("GrainKeyringAccountIDs", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []types.AccountID
	for rows.Next() {
		var id types.AccountID
		if err := rows.Scan(&id); err != nil {
			return nil, exc.WrapError("GrainKeyringAccountIDs", err)
		}
		ret = append(ret, id)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("GrainKeyringAccountIDs", err)
	}
	return ret, nil
}

// encodeCapnp encodes a capnp struct in the format we store in the database,
// i.e. a single packed segment.
func encodeCapnp[T ~capnp.StructKind](v T) ([]byte, error) {
	// We don't strictly need to canonicalize, but it's expedient.
	buf, err := capnp.Canonicalize(capnp.Struct(v))
	if err != nil {
		return nil, err
	}
	return packed.Pack(nil, buf), nil
}

// Inverse of encodeCapnp
func decodeCapnp[T ~capnp.StructKind](buf []byte) (T, error) {
	buf, err := packed.Unpack(nil, buf)
	if err != nil {
		return T{}, err
	}
	msg := &capnp.Message{Arena: capnp.SingleSegment(buf)}
	ptr, err := msg.Root()
	return T(ptr.Struct()), err
}

func (tx Tx) SetGrainViewInfo(grainID string, viewInfo grain.UiView_ViewInfo) error {
	buf, err := encodeCapnp(viewInfo)
	if err != nil {
		return err
	}
	_, err = tx.sqlTx.Exec(
		`UPDATE grains
		SET cachedViewInfo = ?
		WHERE id = ?`,
		buf,
		grainID,
	)
	return err
}

// GrainViewInfo returns the cached ViewInfo for a grain. The cache is written
// when a UI session for the grain boots (see main.getWebSession), so ok is
// false if the grain has never been opened. Callers must not start a
// container as a side effect of a lookup.
func (tx Tx) GrainViewInfo(grainID types.GrainID) (viewInfo grain.UiView_ViewInfo, ok bool, err error) {
	var buf []byte
	err = tx.sqlTx.QueryRow(
		`SELECT cachedViewInfo FROM grains WHERE id = ?`,
		grainID,
	).Scan(&buf)
	if errors.Is(err, sql.ErrNoRows) {
		return grain.UiView_ViewInfo{}, false, nil
	}
	if err != nil {
		return grain.UiView_ViewInfo{}, false, exc.WrapError("GrainViewInfo", err)
	}
	if len(buf) == 0 {
		return grain.UiView_ViewInfo{}, false, nil
	}
	viewInfo, err = decodeCapnp[grain.UiView_ViewInfo](buf)
	if err != nil {
		return grain.UiView_ViewInfo{}, false, exc.WrapError("GrainViewInfo", err)
	}
	return viewInfo, true, nil
}

// A SturdyRefKey is the data by which a sturdyRef may be fetched from the database (using
// RestoreSturdyRef).
type SturdyRefKey struct {
	Token     []byte
	OwnerType string
	Owner     types.AccountID
}

// A SturdyRefValue is a persistent value stored in the database, which may be fetched
// via RestoreSturdyRef.
type SturdyRefValue struct {
	Expires  time.Time
	GrainID  types.GrainID
	ObjectID capnp.Struct

	// Label is the human-readable description a grain supplied when it saved
	// the capability. Only ownerType='grain' rows use it.
	Label string

	// SealedToken is the bearer token encrypted with the session key. Only
	// ownerType='grain' rows use it; FindGrainObjectRef returns it so a
	// second save of the same object can hand back the original token.
	SealedToken []byte

	// AttenuatedPermissions is the t/f permission cap stored when a powerbox
	// offer was attached to another grain (M17-13). Empty for ordinary rows
	// (the column is NULL there).
	AttenuatedPermissions string
}

// Save a SturdyRef in the database. k's token must not be nil. Returns the sha256
// hash of the token, which serves as a key in the database.
func (tx Tx) SaveSturdyRef(k SturdyRefKey, v SturdyRefValue) ([sha256.Size]byte, error) {
	if k.Token == nil {
		panic("Called SaveSturdyRef with nil token")
	}
	hash := sha256.Sum256(k.Token)
	var grainID *types.GrainID
	if v.GrainID != "" {
		grainID = &v.GrainID
	}
	var (
		objectID []byte
		err      error
	)
	if v.ObjectID.IsValid() {
		objectID, err = encodeCapnp(v.ObjectID)
	}
	if err != nil {
		return hash, err
	}
	_, err = tx.sqlTx.Exec(
		`INSERT INTO sturdyRefs
			( sha256
			, ownerType
			, owner
			, expires
			, grainId
			, objectId
			, createdAt
			, label
			, token
			, attenuatedPermissions
			)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
		hash[:],
		k.OwnerType,
		k.Owner,
		v.Expires.Unix(),
		grainID,
		objectID,
		time.Now().Unix(),
		nullString(v.Label),
		v.SealedToken,
		nullString(v.AttenuatedPermissions),
	)
	return hash, err
}

// FindGrainObjectRef looks up an owner grain's saved reference by the source
// grain and the canonical object id the app returned from AppPersistent.save.
// owner is the grain holding the row, grainID is the grain that hosts the
// object; for a grain's own saved capability they are the same. A powerbox
// attachment into target T of an object hosted by S is (T, S, objectID). The
// boolean reports whether a row exists. Callers use it to reuse an existing
// token instead of creating a second row for the same object.
func (tx Tx) FindGrainObjectRef(owner, grainID types.GrainID, objectID capnp.Struct) (SturdyRefValue, bool, error) {
	objectIDBytes, err := encodeCapnp(objectID)
	if err != nil {
		return SturdyRefValue{}, false, err
	}
	var (
		expires int64
		oid     []byte
		gid     *types.GrainID
		label   sql.NullString
		token   []byte
		capStr  sql.NullString
		ret     SturdyRefValue
	)
	err = tx.sqlTx.QueryRow(
		`SELECT expires, grainId, objectId, label, token, attenuatedPermissions
		FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ? AND grainId = ? AND objectId = ?
		LIMIT 1`,
		owner,
		grainID,
		objectIDBytes,
	).Scan(&expires, &gid, &oid, &label, &token, &capStr)
	if errors.Is(err, sql.ErrNoRows) {
		return ret, false, nil
	}
	if err != nil {
		return ret, false, err
	}
	ret.Expires = time.Unix(expires, 0)
	if gid != nil {
		ret.GrainID = *gid
	}
	if len(oid) > 0 {
		ret.ObjectID, err = decodeCapnp[capnp.Struct](oid)
		if err != nil {
			return SturdyRefValue{}, false, err
		}
	}
	if label.Valid {
		ret.Label = label.String
	}
	if capStr.Valid {
		ret.AttenuatedPermissions = capStr.String
	}
	ret.SealedToken = token
	return ret, true, nil
}

// Restore a SturdyRef from the database.
func (tx Tx) RestoreSturdyRef(k SturdyRefKey) (SturdyRefValue, error) {
	hash := sha256.Sum256(k.Token)
	row := tx.sqlTx.QueryRow(
		`SELECT expires, grainId, objectId, attenuatedPermissions
		FROM sturdyRefs
		WHERE
			ownerType = ?
			AND owner = ?
			AND sha256 = ?
			AND expires > ?
		`,
		k.OwnerType,
		k.Owner,
		hash[:],
		time.Now().Unix(),
	)
	var (
		expires  int64
		objectID []byte
		grainID  *types.GrainID
		capStr   sql.NullString

		ret SturdyRefValue
	)
	err := row.Scan(&expires, &grainID, &objectID, &capStr)
	err = exc.WrapError("RestoreSturdyRef", err)
	if err != nil {
		return ret, err
	}
	ret.Expires = time.Unix(expires, 0)
	if len(objectID) > 0 {
		ret.ObjectID, err = decodeCapnp[capnp.Struct](objectID)
	}
	if grainID != nil {
		ret.GrainID = *grainID
	}
	if capStr.Valid {
		ret.AttenuatedPermissions = capStr.String
	}
	return ret, err
}

// Delete a sturdyref from the database.
func (tx Tx) DeleteSturdyRef(k SturdyRefKey) error {
	hash := sha256.Sum256(k.Token)
	_, err := tx.sqlTx.Exec(`DELETE FROM sturdyRefs WHERE sha256 = ?`, hash[:])
	return err
}

// DeleteGrainRefByToken deletes one sturdyRef a grain saved, named by its
// token, and returns the deleted row so the caller can decide whether that was
// the last reference to its object (M4-03b).
//
// The delete is scoped to ownerType='grain' and this grain: a token saved by
// another grain, or held by an account's keyring, can never be dropped through
// this path even if it leaked. A token that names no row is not an error --
// SandstormApi.drop is idempotent by contract (grain.capnp) -- so the caller
// distinguishes "nothing was there" (found == false) from a failure.
func (tx Tx) DeleteGrainRefByToken(grainID types.GrainID, token []byte) (SturdyRefValue, bool, error) {
	hash := sha256.Sum256(token)
	var (
		oid    []byte
		label  sql.NullString
		gid    sql.NullString
		capStr sql.NullString
		ret    SturdyRefValue
	)
	err := tx.sqlTx.QueryRow(
		`SELECT objectId, label, grainId, attenuatedPermissions FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ? AND sha256 = ?`,
		grainID,
		hash[:],
	).Scan(&oid, &label, &gid, &capStr)
	if errors.Is(err, sql.ErrNoRows) {
		return ret, false, nil
	}
	if err != nil {
		return ret, false, exc.WrapError("DeleteGrainRefByToken", err)
	}
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ? AND sha256 = ?`,
		grainID,
		hash[:],
	); err != nil {
		return ret, false, exc.WrapError("DeleteGrainRefByToken", err)
	}
	ret.GrainID = grainID
	if gid.Valid && gid.String != "" {
		ret.GrainID = types.GrainID(gid.String)
	}
	if label.Valid {
		ret.Label = label.String
	}
	if capStr.Valid {
		ret.AttenuatedPermissions = capStr.String
	}
	if len(oid) > 0 {
		ret.ObjectID, err = decodeCapnp[capnp.Struct](oid)
		if err != nil {
			return SturdyRefValue{}, false, err
		}
	}
	return ret, true, nil
}

// ErrAmbiguousCapabilityPrefix is returned by DeleteGrainRefByHashPrefix when
// the prefix matches more than one saved capability of the grain. Revoking is
// destructive, so an ambiguous id is refused rather than picking one row.
var ErrAmbiguousCapabilityPrefix = errors.New(
	"capability hash prefix matches more than one saved capability")

// DeleteGrainRefByHashPrefix deletes one sturdyRef the grain saved, named by a
// prefix of the row's sha256 (the 8-byte TokenHashPrefix the listing returns),
// and returns the deleted row so the caller can decide whether that was the
// last reference to its object (M8-02).
//
// Like DeleteGrainRefByToken it is scoped to ownerType='grain' and this grain:
// a token saved by another grain or a row held by an account's keyring can
// never be dropped through this path. A prefix matching no row is not an
// error (found == false, idempotent success); a prefix matching more than one
// row returns ErrAmbiguousCapabilityPrefix and deletes nothing.
func (tx Tx) DeleteGrainRefByHashPrefix(grainID types.GrainID, hashPrefix []byte) (SturdyRefValue, bool, error) {
	if len(hashPrefix) == 0 || len(hashPrefix) > sha256.Size {
		return SturdyRefValue{}, false, errors.New("invalid capability hash prefix length")
	}
	rows, err := tx.sqlTx.Query(
		`SELECT sha256, objectId, label, grainId, attenuatedPermissions FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ?
			AND substr(sha256, 1, ?) = ?
		LIMIT 2`,
		grainID, len(hashPrefix), hashPrefix,
	)
	if err != nil {
		return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
	}
	type match struct {
		hash   []byte
		oid    []byte
		label  sql.NullString
		gid    sql.NullString
		capStr sql.NullString
	}
	var matches []match
	for rows.Next() {
		var m match
		if err := rows.Scan(&m.hash, &m.oid, &m.label, &m.gid, &m.capStr); err != nil {
			_ = rows.Close()
			return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
		}
		matches = append(matches, m)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
	}
	_ = rows.Close()
	if len(matches) == 0 {
		return SturdyRefValue{}, false, nil
	}
	if len(matches) > 1 {
		return SturdyRefValue{}, false, ErrAmbiguousCapabilityPrefix
	}
	m := matches[0]
	if _, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ? AND sha256 = ?`,
		grainID, m.hash,
	); err != nil {
		return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
	}
	ret := SturdyRefValue{GrainID: grainID}
	if m.gid.Valid && m.gid.String != "" {
		ret.GrainID = types.GrainID(m.gid.String)
	}
	if m.label.Valid {
		ret.Label = m.label.String
	}
	if m.capStr.Valid {
		ret.AttenuatedPermissions = m.capStr.String
	}
	if len(m.oid) > 0 {
		ret.ObjectID, err = decodeCapnp[capnp.Struct](m.oid)
		if err != nil {
			return SturdyRefValue{}, false, exc.WrapError("DeleteGrainRefByHashPrefix", err)
		}
	}
	return ret, true, nil
}

// CountRefsToObject counts every persistent reference to one of a grain's
// objects: the tokens the grain saved (ownerType='grain') and the open views in
// users' keyrings (ownerType='userkeyring' rows carry the same grainId and
// objectId, see Keyring.AddView). MainView.drop may only fire once this reaches
// zero -- an object a user still has open somewhere is in use, and telling the
// app to free it would delete data under that view.
func (tx Tx) CountRefsToObject(grainID types.GrainID, objectID capnp.Struct) (int, error) {
	oid, err := encodeCapnp(objectID)
	if err != nil {
		return 0, err
	}
	var n int
	err = tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM sturdyRefs WHERE grainId = ? AND objectId = ?`,
		grainID,
		oid,
	).Scan(&n)
	return n, exc.WrapError("CountRefsToObject", err)
}

// DeleteRefsToObject removes the grain-saved references to one object and
// reports how many rows went away. Keyring views are deliberately left alone:
// a user's keyring entry is theirs, not the grain's to delete, and the shell's
// grain list does not show per-view rows. Callers that need to know whether
// anything still refers to the object use CountRefsToObject.
//
// Because the WHERE clause matches grainId/objectId, this also removes
// cross-grain powerbox attachments owned by other grains whose row points at
// this source object (owner=T, grainId=source, objectId=...). That is
// deliberate: the source object is gone, so every incoming reference to it is
// dead.
func (tx Tx) DeleteRefsToObject(grainID types.GrainID, objectID capnp.Struct) (int, error) {
	oid, err := encodeCapnp(objectID)
	if err != nil {
		return 0, err
	}
	res, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE ownerType = 'grain' AND grainId = ? AND objectId = ?`,
		grainID,
		oid,
	)
	if err != nil {
		return 0, exc.WrapError("DeleteRefsToObject", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteRefsToObject", err)
	}
	return int(n), nil
}

// SavedCapability is one entry in the grain owner's list of the capabilities
// the grain has saved (SandstormApi.save). It carries no token: the token is a
// bearer secret, and the listing exists so the owner can recognize and revoke a
// saved capability, not restore it.
type SavedCapability struct {
	// TokenHashPrefix is the first 8 bytes of the token's sha256. It
	// identifies the row (and can be echoed back by a revoke request)
	// without being usable as a token.
	TokenHashPrefix []byte
	Label           string
	ObjectID        capnp.Struct
	// GrainID is the grain the saved reference points at, as stored in
	// sturdyRefs.grainId. For an object saved through SandstormApi.save it
	// is the saving grain itself. For a cross-grain powerbox attachment
	// owned by this grain it is the source grain. Empty when the column is
	// NULL.
	GrainID types.GrainID
	// AttenuatedPermissions is the stored permission cap of a cross-grain
	// attachment (empty for an ordinary saved reference).
	AttenuatedPermissions string
	// CreatedAt is zero for rows that predate the column (imported data and
	// databases from before M4-03a).
	CreatedAt time.Time
}

// GrainSavedCapabilities lists the capabilities the grain has saved or had
// attached to it by a powerbox offer, newest first. It is scoped by owner:
// rows owned by this grain include its own saved capabilities (grainId ==
// owner) and any cross-grain attachments accepted into it (grainId != owner).
func (tx Tx) GrainSavedCapabilities(grainID types.GrainID) ([]SavedCapability, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT sha256, label, objectId, createdAt, grainId, attenuatedPermissions
		FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ?
		ORDER BY createdAt DESC, sha256`,
		grainID,
	)
	if err != nil {
		return nil, exc.WrapError("GrainSavedCapabilities", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []SavedCapability
	for rows.Next() {
		var (
			hash      []byte
			label     sql.NullString
			oid       []byte
			createdAt sql.NullInt64
			grainCol  sql.NullString
			capStr    sql.NullString
			entry     SavedCapability
		)
		if err := rows.Scan(&hash, &label, &oid, &createdAt, &grainCol, &capStr); err != nil {
			return nil, exc.WrapError("GrainSavedCapabilities", err)
		}
		const prefixLen = 8
		if len(hash) > prefixLen {
			hash = hash[:prefixLen]
		}
		entry.TokenHashPrefix = append([]byte(nil), hash...)
		if label.Valid {
			entry.Label = label.String
		}
		if grainCol.Valid {
			entry.GrainID = types.GrainID(grainCol.String)
		}
		if capStr.Valid {
			entry.AttenuatedPermissions = capStr.String
		}
		if len(oid) > 0 {
			entry.ObjectID, err = decodeCapnp[capnp.Struct](oid)
			if err != nil {
				return nil, exc.WrapError("GrainSavedCapabilities", err)
			}
		}
		if createdAt.Valid {
			entry.CreatedAt = time.Unix(createdAt.Int64, 0)
		}
		ret = append(ret, entry)
	}
	return ret, exc.WrapError("GrainSavedCapabilities", rows.Err())
}

// AttachedCapabilityRow is one cross-grain powerbox attachment owned by a
// target grain (M17-13): a sturdyRefs row with ownerType='grain', owner=target,
// grainId=source (some other grain) and an object id on the source.
type AttachedCapabilityRow struct {
	SealedToken           []byte
	Label                 string
	SourceGrain           types.GrainID
	ObjectID              capnp.Struct
	AttenuatedPermissions string
	CreatedAt             time.Time
	Expires               time.Time
}

// GrainAttachedCapabilities lists the unexpired powerbox attachments owned by
// grainID (grain-owned sturdyRefs whose grainId is a different grain), newest
// first. These are the rows SandstormApi.listAttachedCapabilities returns to
// the target grain's own container.
func (tx Tx) GrainAttachedCapabilities(grainID types.GrainID) ([]AttachedCapabilityRow, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT token, label, grainId, objectId, attenuatedPermissions, createdAt, expires
		FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ?
			AND grainId IS NOT NULL AND grainId <> ?
			AND objectId IS NOT NULL AND expires > ?
		ORDER BY createdAt DESC, sha256`,
		grainID, grainID, time.Now().Unix(),
	)
	if err != nil {
		return nil, exc.WrapError("GrainAttachedCapabilities", err)
	}
	defer func() { _ = rows.Close() }()
	var ret []AttachedCapabilityRow
	for rows.Next() {
		var (
			sealed    []byte
			label     sql.NullString
			source    sql.NullString
			oid       []byte
			capStr    sql.NullString
			createdAt sql.NullInt64
			expires   int64
		)
		if err := rows.Scan(&sealed, &label, &source, &oid, &capStr, &createdAt, &expires); err != nil {
			return nil, exc.WrapError("GrainAttachedCapabilities", err)
		}
		row := AttachedCapabilityRow{
			SealedToken: sealed,
			Expires:     time.Unix(expires, 0),
		}
		if label.Valid {
			row.Label = label.String
		}
		if source.Valid {
			row.SourceGrain = types.GrainID(source.String)
		}
		if capStr.Valid {
			row.AttenuatedPermissions = capStr.String
		}
		if createdAt.Valid {
			row.CreatedAt = time.Unix(createdAt.Int64, 0)
		}
		if len(oid) > 0 {
			row.ObjectID, err = decodeCapnp[capnp.Struct](oid)
			if err != nil {
				return nil, exc.WrapError("GrainAttachedCapabilities", err)
			}
		}
		ret = append(ret, row)
	}
	return ret, exc.WrapError("GrainAttachedCapabilities", rows.Err())
}

// GrainAttachmentByHash looks up one live cross-grain attachment owned by
// owner, named by sha256 (the row's primary key). It is the membrane's
// per-call existence/expiry check; a row whose owner no longer owns a live
// grant is handled by the caller's permission resolution.
func (tx Tx) GrainAttachmentByHash(owner types.GrainID, sha []byte) (SturdyRefValue, bool, error) {
	var (
		expires int64
		oid     []byte
		gid     sql.NullString
		label   sql.NullString
		token   []byte
		capStr  sql.NullString
		ret     SturdyRefValue
	)
	err := tx.sqlTx.QueryRow(
		`SELECT expires, grainId, objectId, label, token, attenuatedPermissions
		FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ? AND sha256 = ?
			AND grainId IS NOT NULL AND grainId <> owner
			AND objectId IS NOT NULL AND expires > ?`,
		owner, sha, time.Now().Unix(),
	).Scan(&expires, &gid, &oid, &label, &token, &capStr)
	if errors.Is(err, sql.ErrNoRows) {
		return ret, false, nil
	}
	if err != nil {
		return ret, false, exc.WrapError("GrainAttachmentByHash", err)
	}
	ret.Expires = time.Unix(expires, 0)
	if gid.Valid {
		ret.GrainID = types.GrainID(gid.String)
	}
	if label.Valid {
		ret.Label = label.String
	}
	if capStr.Valid {
		ret.AttenuatedPermissions = capStr.String
	}
	ret.SealedToken = token
	if len(oid) > 0 {
		ret.ObjectID, err = decodeCapnp[capnp.Struct](oid)
		if err != nil {
			return SturdyRefValue{}, false, exc.WrapError("GrainAttachmentByHash", err)
		}
	}
	return ret, true, nil
}

// DeleteGrainAttachmentsByOwner deletes every cross-grain attachment owned by
// grainID (grainId != owner). PermanentlyDeleteGrain calls it in the delete
// transaction so an attachment cannot outlive its target grain.
func (tx Tx) DeleteGrainAttachmentsByOwner(grainID types.GrainID) (int, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ?
			AND grainId IS NOT NULL AND grainId <> ?`,
		grainID, grainID,
	)
	if err != nil {
		return 0, exc.WrapError("DeleteGrainAttachmentsByOwner", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteGrainAttachmentsByOwner", err)
	}
	return int(n), nil
}

// DeleteGrainAttachmentByHash deletes one cross-grain attachment owned by
// owner, named by its sha256. It is the lazy-revocation cleanup when the
// owner's live grant on the source grain is gone.
func (tx Tx) DeleteGrainAttachmentByHash(owner types.GrainID, sha []byte) (int, error) {
	res, err := tx.sqlTx.Exec(
		`DELETE FROM sturdyRefs
		WHERE ownerType = 'grain' AND owner = ? AND sha256 = ?
			AND grainId IS NOT NULL AND grainId <> owner`,
		owner, sha,
	)
	if err != nil {
		return 0, exc.WrapError("DeleteGrainAttachmentByHash", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, exc.WrapError("DeleteGrainAttachmentByHash", err)
	}
	return int(n), nil
}

// UpdateGrainAttachmentAttenuation replaces the stored permission cap of an
// existing cross-grain attachment, identified by (owner, grainId, objectId).
// It is the narrowing path when an offer is accepted again for the same
// (target, source, object): the row and its token are kept, the cap becomes the
// bitwise intersection so a repeat acceptance can never widen.
func (tx Tx) UpdateGrainAttachmentAttenuation(
	owner, grainID types.GrainID,
	objectID capnp.Struct,
	attenuated string,
) error {
	oid, err := encodeCapnp(objectID)
	if err != nil {
		return exc.WrapError("UpdateGrainAttachmentAttenuation", err)
	}
	_, err = tx.sqlTx.Exec(
		`UPDATE sturdyRefs
		SET attenuatedPermissions = ?
		WHERE ownerType = 'grain' AND owner = ? AND grainId = ? AND objectId = ?`,
		nullString(attenuated), owner, grainID, oid,
	)
	return exc.WrapError("UpdateGrainAttachmentAttenuation", err)
}
