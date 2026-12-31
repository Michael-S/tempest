package servermain

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strconv"
	"time"

	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// The admin operations shared by the server-rendered /admin panel (M3-07b)
// and AdminSession (M3-09). Both surfaces call these functions and the same
// writeAudit helper, so the HTML panel and the capnp API cannot drift.

var (
	// ErrAdminRequired is returned by authorizeAdmin for a caller whose
	// current role is not admin, and for an account that no longer exists.
	ErrAdminRequired = errors.New("admin access required")

	// ErrAdminSelfAction refuses a destructive change to the acting
	// admin's own account: self-demotion, self-disable or self-delete can
	// lock the last admin out of the server.
	ErrAdminSelfAction = errors.New("an admin cannot change or delete their own account")

	// ErrInvalidRole is returned by adminChangeRole for a role that is not
	// one of types.Role's constants.
	ErrInvalidRole = errors.New("invalid role")
)

// authorizeAdmin checks that accountID currently has the admin role. The role
// is read from the database, never from a client-supplied flag, so a demotion
// takes effect on the caller's next request. It is the one check both the
// HTTP routes (via requireAdmin) and AdminSession use (M3-09 R6).
func authorizeAdmin(tx database.Tx, accountID types.AccountID) error {
	role, err := tx.AccountRole(accountID)
	if errors.Is(err, database.ErrNoSuchAccount) {
		return ErrAdminRequired
	}
	if err != nil {
		return err
	}
	if !role.IsValid() || !role.Encompasses(types.RoleAdmin) {
		return ErrAdminRequired
	}
	return nil
}

// checkAdminSelf refuses actor == target. The HTTP handlers resolve the target
// from the path and call it before beginning a transaction; AdminSession calls
// it here so a direct RPC cannot bypass the panel's guard.
func checkAdminSelf(actor, target types.AccountID) error {
	if target == actor {
		return ErrAdminSelfAction
	}
	return nil
}

// adminChangeRole sets target's role and records one audit row. A no-op change
// writes no row. It returns database.ErrNoSuchAccount for an unknown target.
func adminChangeRole(
	s *server,
	tx database.Tx,
	actor, target types.AccountID,
	role types.Role,
) error {
	if err := checkAdminSelf(actor, target); err != nil {
		return err
	}
	if !role.IsValid() {
		return ErrInvalidRole
	}
	oldRole, err := tx.AccountRole(target)
	if err != nil {
		return err
	}
	if oldRole == role {
		return nil
	}
	if err := tx.SetAccountRole(target, role); err != nil {
		return err
	}
	return s.writeAudit(tx, actor, auditActionRole, string(target),
		"from="+string(oldRole)+" to="+string(role))
}

// adminChangeDisabled disables or re-enables target and records one audit row.
// Disabling also revokes every session of the account in the same transaction;
// the returned session ids must be marked revoked in the in-process validator
// after the commit (the validator caches positives for up to 30 s).
func adminChangeDisabled(
	s *server,
	tx database.Tx,
	actor, target types.AccountID,
	disabled bool,
	now time.Time,
) ([]string, error) {
	if err := checkAdminSelf(actor, target); err != nil {
		return nil, err
	}
	if _, err := tx.AccountRole(target); err != nil {
		return nil, err
	}
	sessionIDs, err := tx.AccountSessionIDs(target)
	if err != nil {
		return nil, err
	}
	if err := tx.SetAccountDisabled(target, disabled, now); err != nil {
		return nil, err
	}
	action := auditActionDisable
	if !disabled {
		action = auditActionEnable
	}
	if disabled {
		if _, err := tx.RevokeAllSessions(target, "", now); err != nil {
			return nil, err
		}
	}
	if err := s.writeAudit(tx, actor, action, string(target), ""); err != nil {
		return nil, err
	}
	return sessionIDs, nil
}

// adminDeleteUser deletes target. When the account still owns grains,
// purgeGrains decides their fate first: true purges each grain and its data,
// false transfers them to the acting admin's keyring. Grains must be handled
// before the account transaction because purgeGrain stops and waits the
// container and removes the directory in its own transactions.
//
// It returns the target's session ids, which the caller marks revoked after
// the commit (see adminChangeDisabled).
func (s *server) adminDeleteUser(
	actor, target types.AccountID,
	purgeGrains bool,
) (sessionIDs []string, grains int, err error) {
	if err := checkAdminSelf(actor, target); err != nil {
		return nil, 0, err
	}
	grainIDs, sessionIDs, err := s.adminDeleteSnapshot(target)
	if err != nil {
		return nil, 0, err
	}
	if purgeGrains {
		for _, grainID := range grainIDs {
			if err := s.purgeGrain(grainID); err != nil {
				return nil, len(grainIDs), err
			}
		}
	}

	tx, err := s.db.BeginWrite()
	if err != nil {
		return nil, len(grainIDs), err
	}
	defer tx.Rollback()
	if !purgeGrains {
		if _, err := tx.TransferGrains(target, actor); err != nil {
			return nil, len(grainIDs), err
		}
		// Ownership resolves permissions, but the shell lists what the
		// keyring holds; give the new owner an entry per grain.
		for _, grainID := range grainIDs {
			if err := tx.AccountKeyring(actor).AttachGrain(grainID, nil); err != nil {
				return nil, len(grainIDs), err
			}
		}
	}
	if err := tx.DeleteAccount(target); err != nil {
		return nil, len(grainIDs), err
	}
	mode := "delete"
	if !purgeGrains {
		mode = "transfer"
	}
	detail := "mode=" + mode + " grains=" + strconv.Itoa(len(grainIDs))
	if err := s.writeAudit(tx, actor, auditActionDelete, string(target), detail); err != nil {
		return nil, len(grainIDs), err
	}
	if err := tx.Commit(); err != nil {
		return nil, len(grainIDs), err
	}
	// M17-16: the deleted account's open capabilities stop working at once.
	s.revokeCapabilities(capFilter{accountID: target})
	return sessionIDs, len(grainIDs), nil
}

// adminDeleteSnapshot reads what adminDeleteUser needs from one short
// transaction and releases it before any purge runs: SQLite (and the purge's
// own transactions) cannot write behind an open reader.
func (s *server) adminDeleteSnapshot(target types.AccountID) (
	grainIDs []types.GrainID,
	sessionIDs []string,
	err error,
) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	if _, err := tx.AccountByID(target); err != nil {
		return nil, nil, err
	}
	grainIDs, err = tx.GrainsOwnedBy(target)
	if err != nil {
		return nil, nil, err
	}
	sessionIDs, err = tx.AccountSessionIDs(target)
	if err != nil {
		return nil, nil, err
	}
	return grainIDs, sessionIDs, nil
}

// dataDiskBytes sums the regular files under the grain and package data
// directories, for AdminSession.stats. A missing root counts as zero (a fresh
// install); other walk errors are ignored so a permission problem does not
// make the admin dashboard fail. The size is best-effort and only for display.
func (s *server) dataDiskBytes() uint64 {
	var total uint64
	for _, root := range []string{s.grainsDir(), s.packagesDir()} {
		_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.Type().IsRegular() {
				if info, err := d.Info(); err == nil && info.Size() > 0 {
					total += uint64(info.Size())
				}
			}
			return nil
		})
	}
	return total
}
