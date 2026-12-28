package database

// Guest account conversion and explicit merge (M17-21).
//
// Every query here runs inside the caller's transaction: the HTTP handler
// opens one transaction, calls ConvertAnonymousAccount, writes the audit row
// and commits, so a failure leaves no partial moves. PreviewAccountMerge uses
// a SQLite savepoint to run the same move logic and roll it back, which keeps
// the confirmation shown to the user identical to what confirm commits.

import (
	"database/sql"
	"errors"
	"sort"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

var (
	// ErrNotAnonymousAccount reports a conversion source that is not a guest
	// identity (no anonymous credential, or a non-visitor role).
	ErrNotAnonymousAccount = errors.New("account is not an anonymous guest")

	// ErrSelfConversion reports guest == target.
	ErrSelfConversion = errors.New("cannot convert an account into itself")

	// ErrTargetDisabled reports a conversion target an admin disabled.
	ErrTargetDisabled = errors.New("target account is disabled")

	// ErrNamedTargetRequired reports a conversion target that has no login
	// credential (for example another guest).
	ErrNamedTargetRequired = errors.New("target account must be a named account")

	// ErrGuestDisabled reports a disabled guest account.
	ErrGuestDisabled = errors.New("guest account is disabled")
)

// MergeConflict is one collision the confirmation page must report. Grain
// conflicts carry the grain id and its title (or the id when no title row is
// readable); kinds is sorted and drawn from "keyring", "grant", "org",
// "published" and "notification". An organization-membership collision has no
// grain, so it is reported with an empty GrainID and the organization name (or
// id) as Title.
type MergeConflict struct {
	GrainID types.GrainID `json:"grainId"`
	Title   string        `json:"title"`
	Kinds   []string      `json:"kinds"`
}

// MergeSummary is the counts and conflicts of a guest merge or conversion.
// Counts are the rows actually moved to the target (rows dropped as duplicate
// conflicts are not counted). Conflicts is never nil.
type MergeSummary struct {
	Grains               int             `json:"grains"`
	KeyringEntries       int             `json:"keyringEntries"`
	Grants               int             `json:"grants"`
	OrgMembers           int             `json:"orgMembers"`
	Packages             int             `json:"packages"`
	APITokens            int             `json:"apiTokens"`
	Activity             int             `json:"activity"`
	OngoingNotifications int             `json:"ongoingNotifications"`
	PublishedSites       int             `json:"publishedSites"`
	Transfers            int             `json:"transfers"`
	Conflicts            []MergeConflict `json:"conflicts"`

	// GuestSessionIDs are the guest's session rows, collected before the guest
	// account is deleted so the caller can revoke them in the validator and
	// capability registry. Not part of the JSON confirmation payload.
	GuestSessionIDs []string `json:"-"`
}

// AccountIsAnonymous reports whether accountID is a guest identity: an
// existing account with the visitor role and a non-login anonymous credential.
// A missing account is not anonymous.
func (tx Tx) AccountIsAnonymous(accountID types.AccountID) (bool, error) {
	var role string
	err := tx.sqlTx.QueryRow(
		`SELECT role FROM accounts WHERE id = ?`, accountID,
	).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, exc.WrapError("AccountIsAnonymous: role", err)
	}
	if types.Role(role) != types.RoleVisitor {
		return false, nil
	}
	var one int
	err = tx.sqlTx.QueryRow(
		`SELECT 1 FROM credentials
		WHERE accountId = ? AND type = ? AND login = FALSE LIMIT 1`,
		accountID, types.AnonymousCredential,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, exc.WrapError("AccountIsAnonymous: credential", err)
	}
	return true, nil
}

// validateMerge checks both sides of a merge. It returns ErrNoSuchAccount for
// a missing guest or target.
func (tx Tx) validateMerge(guestID, targetID types.AccountID) error {
	if guestID == targetID {
		return ErrSelfConversion
	}
	if _, err := tx.AccountRole(guestID); err != nil {
		return err
	}
	anonymous, err := tx.AccountIsAnonymous(guestID)
	if err != nil {
		return err
	}
	if !anonymous {
		return ErrNotAnonymousAccount
	}
	guestDisabled, err := tx.AccountDisabled(guestID)
	if err != nil {
		return err
	}
	if guestDisabled {
		return ErrGuestDisabled
	}
	if _, err := tx.AccountRole(targetID); err != nil {
		return err
	}
	targetDisabled, err := tx.AccountDisabled(targetID)
	if err != nil {
		return err
	}
	if targetDisabled {
		return ErrTargetDisabled
	}
	var loginCreds int
	if err := tx.sqlTx.QueryRow(
		`SELECT COUNT(*) FROM credentials
		WHERE accountId = ? AND login = TRUE`, targetID,
	).Scan(&loginCreds); err != nil {
		return exc.WrapError("validateMerge: target credentials", err)
	}
	if loginCreds == 0 {
		return ErrNamedTargetRequired
	}
	return nil
}

// PreviewAccountMerge validates the pair and returns the counts and conflicts
// a merge would produce without changing any row. It runs the real move logic
// inside a savepoint and rolls the savepoint back.
func (tx Tx) PreviewAccountMerge(guestID, targetID types.AccountID) (MergeSummary, error) {
	if err := tx.validateMerge(guestID, targetID); err != nil {
		return MergeSummary{}, err
	}
	if _, err := tx.sqlTx.Exec(`SAVEPOINT tempest_merge_preview`); err != nil {
		return MergeSummary{}, exc.WrapError("PreviewAccountMerge: savepoint", err)
	}
	summary, mergeErr := tx.mergeAccountResources(guestID, targetID)
	if _, err := tx.sqlTx.Exec(`ROLLBACK TO tempest_merge_preview`); err != nil {
		if mergeErr != nil {
			return MergeSummary{}, mergeErr
		}
		return MergeSummary{}, exc.WrapError("PreviewAccountMerge: rollback", err)
	}
	if _, err := tx.sqlTx.Exec(`RELEASE tempest_merge_preview`); err != nil {
		if mergeErr != nil {
			return MergeSummary{}, mergeErr
		}
		return MergeSummary{}, exc.WrapError("PreviewAccountMerge: release", err)
	}
	if mergeErr != nil {
		return MergeSummary{}, mergeErr
	}
	summary.GuestSessionIDs = nil
	return summary, nil
}

// MergeAccountResources moves every account-scoped row and attribution from a
// guest account to an existing named target. It validates the pair first and
// leaves the guest account row itself in place (ConvertAnonymousAccount deletes
// it). Call it from the caller's transaction.
func (tx Tx) MergeAccountResources(guestID, targetID types.AccountID) (MergeSummary, error) {
	if err := tx.validateMerge(guestID, targetID); err != nil {
		return MergeSummary{}, err
	}
	return tx.mergeAccountResources(guestID, targetID)
}

// ConvertAnonymousAccount validates the pair, moves every guest resource to the
// target, collects the guest session ids, and deletes the guest account, all
// in the caller's transaction.
func (tx Tx) ConvertAnonymousAccount(guestID, targetID types.AccountID) (MergeSummary, error) {
	if err := tx.validateMerge(guestID, targetID); err != nil {
		return MergeSummary{}, err
	}
	summary, err := tx.mergeAccountResources(guestID, targetID)
	if err != nil {
		return MergeSummary{}, err
	}
	sessionIDs, err := tx.AccountSessionIDs(guestID)
	if err != nil {
		return MergeSummary{}, err
	}
	summary.GuestSessionIDs = sessionIDs
	if err := tx.DeleteAccount(guestID); err != nil {
		return MergeSummary{}, err
	}
	return summary, nil
}

func (tx Tx) rowsAffected(query string, args ...any) (int, error) {
	res, err := tx.sqlTx.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// conflictSet accumulates the conflict kinds per grain, plus organization
// conflicts (which have no grain).
type conflictSet struct {
	grain map[types.GrainID]map[string]struct{}
	org   []MergeConflict
}

func newConflictSet() *conflictSet {
	return &conflictSet{grain: make(map[types.GrainID]map[string]struct{})}
}

func (c *conflictSet) addGrain(grainID types.GrainID, kind string) {
	if c.grain[grainID] == nil {
		c.grain[grainID] = make(map[string]struct{})
	}
	c.grain[grainID][kind] = struct{}{}
}

func (c *conflictSet) addOrg(orgID, title, kind string) {
	c.org = append(c.org, MergeConflict{
		Title: title,
		Kinds: []string{kind},
	})
}

func (tx Tx) grainTitle(grainID types.GrainID) string {
	var title string
	err := tx.sqlTx.QueryRow(
		`SELECT title FROM grains WHERE id = ?`, grainID,
	).Scan(&title)
	if err != nil || title == "" {
		return string(grainID)
	}
	return title
}

func (tx Tx) orgTitle(orgID string) string {
	var name string
	err := tx.sqlTx.QueryRow(`SELECT name FROM orgs WHERE id = ?`, orgID).Scan(&name)
	if err != nil || name == "" {
		return orgID
	}
	return name
}

func (c *conflictSet) resolve(tx Tx) ([]MergeConflict, error) {
	grainIDs := make([]types.GrainID, 0, len(c.grain))
	for id := range c.grain {
		grainIDs = append(grainIDs, id)
	}
	sort.Slice(grainIDs, func(i, j int) bool { return grainIDs[i] < grainIDs[j] })
	out := make([]MergeConflict, 0, len(grainIDs)+len(c.org))
	for _, id := range grainIDs {
		kinds := make([]string, 0, len(c.grain[id]))
		for kind := range c.grain[id] {
			kinds = append(kinds, kind)
		}
		sort.Strings(kinds)
		out = append(out, MergeConflict{
			GrainID: id,
			Title:   tx.grainTitle(id),
			Kinds:   kinds,
		})
	}
	org := append([]MergeConflict(nil), c.org...)
	sort.SliceStable(org, func(i, j int) bool {
		return org[i].Title < org[j].Title
	})
	out = append(out, org...)
	return out, nil
}

// mergeAccountResources applies R5's move rules in a fixed order. The caller
// has already validated the pair. All guest rows are snapshotted before any
// mutation so a moved row is never processed twice.
func (tx Tx) mergeAccountResources(guestID, targetID types.AccountID) (MergeSummary, error) {
	var summary MergeSummary
	conflicts := newConflictSet()

	// --- Grains ---------------------------------------------------------
	moved, err := tx.rowsAffected(
		`UPDATE grains SET ownerId = ? WHERE ownerId = ?`, targetID, guestID)
	if err != nil {
		return MergeSummary{}, exc.WrapError("merge: grains", err)
	}
	summary.Grains = moved

	// --- Keyring entries and their userkeyring sturdyRefs ---------------
	type keyringRow struct {
		id             string
		sha            []byte
		appPermissions string
		grainID        sql.NullString
		objectID       []byte
	}
	readKeyring := func(accountID types.AccountID) ([]keyringRow, error) {
		rows, err := tx.sqlTx.Query(
			`SELECT k.id, k.sha256, k.appPermissions,
				COALESCE(k.grainId, s.grainId), k.objectId
			FROM keyringEntries k
				LEFT JOIN sturdyRefs s ON s.sha256 = k.sha256
			WHERE k.accountId = ?
			ORDER BY k.id`, accountID)
		if err != nil {
			return nil, exc.WrapError("merge: keyring snapshot", err)
		}
		defer func() { _ = rows.Close() }()
		var ret []keyringRow
		for rows.Next() {
			var r keyringRow
			if err := rows.Scan(&r.id, &r.sha, &r.appPermissions, &r.grainID, &r.objectID); err != nil {
				return nil, exc.WrapError("merge: keyring scan", err)
			}
			ret = append(ret, r)
		}
		return ret, exc.WrapError("merge: keyring rows", rows.Err())
	}
	type keyringKey struct {
		grainID  string
		hasGrain bool
		objectID string
	}
	keyOf := func(r keyringRow) keyringKey {
		return keyringKey{
			grainID:  r.grainID.String,
			hasGrain: r.grainID.Valid,
			objectID: string(r.objectID),
		}
	}
	guestKeyring, err := readKeyring(guestID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetKeyring, err := readKeyring(targetID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetByKey := make(map[keyringKey]keyringRow, len(targetKeyring))
	for _, r := range targetKeyring {
		targetByKey[keyOf(r)] = r
	}
	for _, r := range guestKeyring {
		if existing, ok := targetByKey[keyOf(r)]; ok {
			guestBits, err := parsePermissions(r.appPermissions)
			if err != nil {
				return MergeSummary{}, err
			}
			targetBits, err := parsePermissions(existing.appPermissions)
			if err != nil {
				return MergeSummary{}, err
			}
			merged := fmtPermissions(unionPermissions(targetBits, guestBits))
			if _, err := tx.sqlTx.Exec(
				`UPDATE keyringEntries SET appPermissions = ?
				WHERE id = ? AND accountId = ?`,
				merged, existing.id, targetID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: keyring union", err)
			}
			if _, err := tx.sqlTx.Exec(
				`DELETE FROM keyringEntries WHERE id = ? AND accountId = ?`,
				r.id, guestID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: keyring delete duplicate", err)
			}
			if _, err := tx.sqlTx.Exec(
				`DELETE FROM sturdyRefs WHERE sha256 = ? AND ownerType = 'userkeyring'`,
				r.sha,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: keyring sturdyRef delete", err)
			}
			conflicts.addGrain(types.GrainID(r.grainID.String), "keyring")
			continue
		}
		if _, err := tx.sqlTx.Exec(
			`UPDATE keyringEntries SET accountId = ? WHERE id = ? AND accountId = ?`,
			targetID, r.id, guestID,
		); err != nil {
			return MergeSummary{}, exc.WrapError("merge: keyring move", err)
		}
		if _, err := tx.sqlTx.Exec(
			`UPDATE sturdyRefs SET owner = ?
			WHERE sha256 = ? AND ownerType = 'userkeyring'`,
			targetID, r.sha,
		); err != nil {
			return MergeSummary{}, exc.WrapError("merge: keyring sturdyRef move", err)
		}
		summary.KeyringEntries++
	}

	// --- Grants ---------------------------------------------------------
	type grantRow struct {
		grainID   types.GrainID
		granteeID types.AccountID
		grantorID types.AccountID
		appPerms  string
		note      string
		createdAt int64
	}
	readGrants := func(accountID types.AccountID) ([]grantRow, error) {
		rows, err := tx.sqlTx.Query(
			`SELECT grainId, granteeId, grantorId, appPermissions, note, createdAt
			FROM grants
			WHERE granteeId = ? OR grantorId = ?
			ORDER BY grainId, granteeId, grantorId`, accountID, accountID)
		if err != nil {
			return nil, exc.WrapError("merge: grants snapshot", err)
		}
		defer func() { _ = rows.Close() }()
		var ret []grantRow
		for rows.Next() {
			var g grantRow
			if err := rows.Scan(&g.grainID, &g.granteeID, &g.grantorID, &g.appPerms, &g.note, &g.createdAt); err != nil {
				return nil, exc.WrapError("merge: grants scan", err)
			}
			ret = append(ret, g)
		}
		return ret, exc.WrapError("merge: grants rows", rows.Err())
	}
	type grantKey struct {
		grainID   types.GrainID
		granteeID types.AccountID
		grantorID types.AccountID
	}
	guestGrants, err := readGrants(guestID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetGrants, err := readGrants(targetID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetGrantPerms := make(map[grantKey]string, len(targetGrants))
	for _, g := range targetGrants {
		targetGrantPerms[grantKey{g.grainID, g.granteeID, g.grantorID}] = g.appPerms
	}
	for _, g := range guestGrants {
		// Guest granted to itself: drop it.
		if g.granteeID == guestID && g.grantorID == guestID {
			if _, err := tx.sqlTx.Exec(
				`DELETE FROM grants WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
				g.grainID, g.granteeID, g.grantorID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: grant self drop", err)
			}
			continue
		}
		if g.granteeID == guestID {
			// Guest holds a grant. A grant from the target to the guest would
			// become a self-grant, so drop it; otherwise merge into the
			// target's grant from the same grantor.
			if g.grantorID == targetID {
				if _, err := tx.sqlTx.Exec(
					`DELETE FROM grants WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
					g.grainID, g.granteeID, g.grantorID,
				); err != nil {
					return MergeSummary{}, exc.WrapError("merge: grant self drop", err)
				}
				continue
			}
			key := grantKey{g.grainID, targetID, g.grantorID}
			if existingPerms, ok := targetGrantPerms[key]; ok {
				guestBits, err := parsePermissions(g.appPerms)
				if err != nil {
					return MergeSummary{}, err
				}
				targetBits, err := parsePermissions(existingPerms)
				if err != nil {
					return MergeSummary{}, err
				}
				merged := fmtPermissions(unionPermissions(targetBits, guestBits))
				if _, err := tx.sqlTx.Exec(
					`UPDATE grants SET appPermissions = ?
					WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
					merged, g.grainID, targetID, g.grantorID,
				); err != nil {
					return MergeSummary{}, exc.WrapError("merge: grant union", err)
				}
				if _, err := tx.sqlTx.Exec(
					`DELETE FROM grants WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
					g.grainID, guestID, g.grantorID,
				); err != nil {
					return MergeSummary{}, exc.WrapError("merge: grant duplicate delete", err)
				}
				conflicts.addGrain(g.grainID, "grant")
				continue
			}
			if _, err := tx.sqlTx.Exec(
				`UPDATE grants SET granteeId = ?
				WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
				targetID, g.grainID, guestID, g.grantorID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: grant move grantee", err)
			}
			summary.Grants++
			continue
		}
		// Guest granted access to someone else.
		if g.granteeID == targetID {
			if _, err := tx.sqlTx.Exec(
				`DELETE FROM grants WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
				g.grainID, g.granteeID, g.grantorID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: grant self drop", err)
			}
			continue
		}
		key := grantKey{g.grainID, g.granteeID, targetID}
		if existingPerms, ok := targetGrantPerms[key]; ok {
			guestBits, err := parsePermissions(g.appPerms)
			if err != nil {
				return MergeSummary{}, err
			}
			targetBits, err := parsePermissions(existingPerms)
			if err != nil {
				return MergeSummary{}, err
			}
			merged := fmtPermissions(unionPermissions(targetBits, guestBits))
			if _, err := tx.sqlTx.Exec(
				`UPDATE grants SET appPermissions = ?
				WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
				merged, g.grainID, g.granteeID, targetID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: grant union", err)
			}
			if _, err := tx.sqlTx.Exec(
				`DELETE FROM grants WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
				g.grainID, g.granteeID, guestID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: grant duplicate delete", err)
			}
			conflicts.addGrain(g.grainID, "grant")
			continue
		}
		if _, err := tx.sqlTx.Exec(
			`UPDATE grants SET grantorId = ?
			WHERE grainId = ? AND granteeId = ? AND grantorId = ?`,
			targetID, g.grainID, g.granteeID, guestID,
		); err != nil {
			return MergeSummary{}, exc.WrapError("merge: grant move grantor", err)
		}
		summary.Grants++
	}

	// --- Organization memberships ---------------------------------------
	readOrgIDs := func(accountID types.AccountID) ([]string, error) {
		rows, err := tx.sqlTx.Query(
			`SELECT orgId FROM orgMembers WHERE accountId = ? ORDER BY orgId`, accountID)
		if err != nil {
			return nil, exc.WrapError("merge: org snapshot", err)
		}
		defer func() { _ = rows.Close() }()
		var ret []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return nil, exc.WrapError("merge: org scan", err)
			}
			ret = append(ret, id)
		}
		return ret, exc.WrapError("merge: org rows", rows.Err())
	}
	guestOrgs, err := readOrgIDs(guestID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetOrgs, err := readOrgIDs(targetID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetOrgSet := make(map[string]bool, len(targetOrgs))
	for _, id := range targetOrgs {
		targetOrgSet[id] = true
	}
	for _, orgID := range guestOrgs {
		if targetOrgSet[orgID] {
			if _, err := tx.sqlTx.Exec(
				`DELETE FROM orgMembers WHERE orgId = ? AND accountId = ?`,
				orgID, guestID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: org duplicate delete", err)
			}
			conflicts.addOrg(orgID, tx.orgTitle(orgID), "org")
			continue
		}
		if _, err := tx.sqlTx.Exec(
			`UPDATE orgMembers SET accountId = ? WHERE orgId = ? AND accountId = ?`,
			targetID, orgID, guestID,
		); err != nil {
			return MergeSummary{}, exc.WrapError("merge: org move", err)
		}
		summary.OrgMembers++
	}

	// --- Packages -------------------------------------------------------
	moved, err = tx.rowsAffected(
		`UPDATE packages SET ownerAccountId = ? WHERE ownerAccountId = ?`,
		targetID, guestID)
	if err != nil {
		return MergeSummary{}, exc.WrapError("merge: packages", err)
	}
	summary.Packages = moved

	// --- API tokens -----------------------------------------------------
	moved, err = tx.rowsAffected(
		`UPDATE apiTokens SET accountId = ? WHERE accountId = ?`, targetID, guestID)
	if err != nil {
		return MergeSummary{}, exc.WrapError("merge: apiTokens", err)
	}
	summary.APITokens = moved

	// --- Activity -------------------------------------------------------
	moved, err = tx.rowsAffected(
		`UPDATE activity SET accountId = ? WHERE accountId = ?`, targetID, guestID)
	if err != nil {
		return MergeSummary{}, exc.WrapError("merge: activity", err)
	}
	summary.Activity = moved

	// --- Ongoing notifications ------------------------------------------
	type notifRow struct {
		id      string
		grainID string
	}
	readNotifications := func(accountID types.AccountID) ([]notifRow, error) {
		rows, err := tx.sqlTx.Query(
			`SELECT id, grainId FROM ongoingNotifications
			WHERE accountId = ? ORDER BY id`, accountID)
		if err != nil {
			return nil, exc.WrapError("merge: notifications snapshot", err)
		}
		defer func() { _ = rows.Close() }()
		var ret []notifRow
		for rows.Next() {
			var n notifRow
			if err := rows.Scan(&n.id, &n.grainID); err != nil {
				return nil, exc.WrapError("merge: notifications scan", err)
			}
			ret = append(ret, n)
		}
		return ret, exc.WrapError("merge: notifications rows", rows.Err())
	}
	guestNotifs, err := readNotifications(guestID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetNotifs, err := readNotifications(targetID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetNotifIDs := make(map[string]bool, len(targetNotifs))
	for _, n := range targetNotifs {
		targetNotifIDs[n.id] = true
	}
	for _, n := range guestNotifs {
		if targetNotifIDs[n.id] {
			if _, err := tx.sqlTx.Exec(
				`DELETE FROM ongoingNotifications WHERE id = ? AND accountId = ?`,
				n.id, guestID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: notification duplicate delete", err)
			}
			conflicts.addGrain(types.GrainID(n.grainID), "notification")
			continue
		}
		if _, err := tx.sqlTx.Exec(
			`UPDATE ongoingNotifications SET accountId = ?
			WHERE id = ? AND accountId = ?`,
			targetID, n.id, guestID,
		); err != nil {
			return MergeSummary{}, exc.WrapError("merge: notification move", err)
		}
		summary.OngoingNotifications++
	}

	// --- Published sites -------------------------------------------------
	type siteRow struct {
		publicID string
		grainID  string
		path     string
	}
	readSites := func(accountID types.AccountID) ([]siteRow, error) {
		rows, err := tx.sqlTx.Query(
			`SELECT publicId, grainId, path FROM publishedSites
			WHERE accountId = ? ORDER BY publicId`, accountID)
		if err != nil {
			return nil, exc.WrapError("merge: published sites snapshot", err)
		}
		defer func() { _ = rows.Close() }()
		var ret []siteRow
		for rows.Next() {
			var s siteRow
			if err := rows.Scan(&s.publicID, &s.grainID, &s.path); err != nil {
				return nil, exc.WrapError("merge: published sites scan", err)
			}
			ret = append(ret, s)
		}
		return ret, exc.WrapError("merge: published sites rows", rows.Err())
	}
	type siteKey struct {
		grainID string
		path    string
	}
	guestSites, err := readSites(guestID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetSites, err := readSites(targetID)
	if err != nil {
		return MergeSummary{}, err
	}
	targetSiteSet := make(map[siteKey]bool, len(targetSites))
	for _, s := range targetSites {
		targetSiteSet[siteKey{s.grainID, s.path}] = true
	}
	for _, s := range guestSites {
		if targetSiteSet[siteKey{s.grainID, s.path}] {
			if _, err := tx.sqlTx.Exec(
				`DELETE FROM publishedSites WHERE publicId = ? AND accountId = ?`,
				s.publicID, guestID,
			); err != nil {
				return MergeSummary{}, exc.WrapError("merge: published site duplicate delete", err)
			}
			conflicts.addGrain(types.GrainID(s.grainID), "published")
			continue
		}
		if _, err := tx.sqlTx.Exec(
			`UPDATE publishedSites SET accountId = ?
			WHERE publicId = ? AND accountId = ?`,
			targetID, s.publicID, guestID,
		); err != nil {
			return MergeSummary{}, exc.WrapError("merge: published site move", err)
		}
		summary.PublishedSites++
	}

	// --- Transfers -------------------------------------------------------
	moved, err = tx.rowsAffected(
		`UPDATE transfers SET accountId = ? WHERE accountId = ?`, targetID, guestID)
	if err != nil {
		return MergeSummary{}, exc.WrapError("merge: transfers", err)
	}
	summary.Transfers = moved

	// --- Attribution columns ---------------------------------------------
	attribution := []string{
		`UPDATE auditLog SET actorId = ? WHERE actorId = ?`,
		`UPDATE settings SET updatedBy = ? WHERE updatedBy = ?`,
		`UPDATE groupRoleMap SET confirmedBy = ? WHERE confirmedBy = ?`,
		`UPDATE invites SET createdBy = ? WHERE createdBy = ?`,
		`UPDATE invites SET usedBy = ? WHERE usedBy = ?`,
	}
	for _, stmt := range attribution {
		if _, err := tx.sqlTx.Exec(stmt, targetID, guestID); err != nil {
			return MergeSummary{}, exc.WrapError("merge: attribution", err)
		}
	}

	resolved, err := conflicts.resolve(tx)
	if err != nil {
		return MergeSummary{}, err
	}
	summary.Conflicts = resolved
	if summary.Conflicts == nil {
		summary.Conflicts = []MergeConflict{}
	}
	return summary, nil
}
