package servermain

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/appids"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/cgroup"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/logging"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/util/exn"
)

type uiViewControllerImpl struct {
	GrainID types.GrainID
	Session session.UserSession
	DB      database.DB
	// Server is the running server, so lifecycle actions can touch runtime
	// state (containers, cached sessions). It is nil for a controller that
	// was built in isolation, e.g. in a unit test; those callers must be
	// able to use the database-only paths.
	Server *server
}

// ErrEmptySharingTokenPermissions is returned when a caller asks for a
// sharing token with an empty permission set while holding at least one
// permission on the grain. An empty request is almost always a UI bug, and
// silently minting a link that grants nothing is what made sharing broken.
var ErrEmptySharingTokenPermissions = errors.New(
	"sharing token request has no permissions, but the caller holds some",
)

// ErrNotGrainOwner is returned when a caller who does not own the grain tries
// to list or revoke its sharing tokens.
var ErrNotGrainOwner = errors.New("only the grain owner can manage sharing links")

// ErrVisitorCannotShare is returned when a caller whose role is below user
// tries to mint a sharing link on a grain it does not own. A guest identity
// (M2-05) can redeem links and open grains, but re-sharing them is reserved
// for real accounts until organizations can express an outside-collaboration
// policy (M3-08).
var ErrVisitorCannotShare = errors.New(
	"visitors cannot create sharing links; log in to share this grain",
)

// ErrInvalidTitle is returned when a grain title is empty after trimming
// whitespace, or longer than maxGrainTitleLen bytes. It is a user error:
// the shell displays it like any other failed action.
var ErrInvalidTitle = errors.New(
	"invalid grain title: it must be non-empty and at most 255 bytes",
)

// maxGrainTitleLen bounds a grain title. Titles are rendered in the shell and
// in sharing UI, so they are kept to a length that fits those surfaces.
const maxGrainTitleLen = 255

// authorizeGrainWrite verifies that the credential's account may modify the
// grain: it must own the grain or hold the admin role. Otherwise ErrNoAccess
// is returned; a grain id with no row is ErrNoSuchGrain.
func authorizeGrainWrite(tx database.Tx, cred types.Credential, grainID types.GrainID) error {
	accountID, err := tx.CredentialAccount(cred)
	if err != nil {
		return exc.WrapError("no account for credential", err)
	}
	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return database.ErrNoSuchGrain
		}
		return exc.WrapError("fetching grain owner", err)
	}
	if owner == accountID {
		return nil
	}
	role, err := tx.CredentialRole(cred)
	if err != nil {
		return exc.WrapError("fetching caller role", err)
	}
	if role.Encompasses(types.RoleAdmin) {
		return nil
	}
	return ErrNoAccess
}

// validateGrainTitle trims and validates a grain or saved-view title. It is
// shared by renameGrain and the shell's per-view rename endpoint (M17-18).
func validateGrainTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" || len(title) > maxGrainTitleLen {
		return "", ErrInvalidTitle
	}
	return title, nil
}

// renameGrain validates and stores a new title for the grain, after checking
// that the caller may modify it. It does not touch the grain's cached
// ViewInfo or its container: the title is not the app's business.
func renameGrain(
	tx database.Tx,
	cred types.Credential,
	grainID types.GrainID,
	title string,
) error {
	title, err := validateGrainTitle(title)
	if err != nil {
		return err
	}
	if err := authorizeGrainWrite(tx, cred, grainID); err != nil {
		return err
	}
	return tx.RenameGrain(grainID, title)
}

// requireGrainOwner verifies that accountID owns grainID.
func requireGrainOwner(tx database.Tx, accountID types.AccountID, grainID types.GrainID) error {
	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return database.ErrNoSuchGrain
		}
		return exc.WrapError("fetching grain owner", err)
	}
	if owner != accountID {
		return ErrNotGrainOwner
	}
	return nil
}

// makeSharingToken mints a sharing token for grainID granting want,
// intersected with the permissions the caller actually holds.
//
// The caller's permission set is sized to the longer of want and the app's
// cached ViewInfo, so that the owner (who always holds every permission) is
// not truncated by the width of the request, and so that an empty request can
// be recognised as the UI bug it is.
func makeSharingToken(
	tx database.Tx,
	accountID types.AccountID,
	grainID types.GrainID,
	want []bool,
	note string,
	expiresInSeconds uint32,
) (string, error) {
	return exn.Try(func(throw exn.Thrower) string {
		isOwner, held, err := lookupPermissions(tx, accountID, grainID)
		throw(err)

		// R6: a visitor may redeem links but must not mint them, even for
		// permissions it holds. Re-sharing by visitors would let a link
		// cascade beyond what the owner intended.
		if !isOwner {
			role, err := tx.AccountRole(accountID)
			throw(err)
			if !role.Encompasses(types.RoleUser) {
				throw(ErrVisitorCannotShare)
			}
		}

		// M3-08: a grain owned by a member of an org that disallows outside
		// collaboration cannot be shared by link at all. Redemption checks
		// membership too, for links minted before the policy was enabled.
		owner, err := tx.GrainOwner(grainID)
		throw(err)
		throw(canCreateSharingLink(tx, owner))

		n := len(want)
		if len(held) > n {
			n = len(held)
		}
		viewInfo, haveViewInfo, err := tx.GrainViewInfo(grainID)
		throw(err)
		if haveViewInfo {
			defs, err := viewInfo.Permissions()
			throw(err)
			if l := defs.Len(); l > n {
				n = l
			}
		}
		callerPerms := make([]bool, n)
		if isOwner {
			for i := range callerPerms {
				callerPerms[i] = true
			}
		} else {
			copy(callerPerms, held)
		}

		if len(want) == 0 {
			holdsAny := false
			for _, p := range callerPerms {
				if p {
					holdsAny = true
					break
				}
			}
			if holdsAny {
				throw(ErrEmptySharingTokenPermissions)
			}
			// The caller genuinely holds nothing: an empty-permission token
			// is the only thing we could mint, so allow it.
		}

		granted := make([]bool, len(want))
		for i := range granted {
			granted[i] = want[i] && callerPerms[i]
		}

		var expires time.Time
		if expiresInSeconds == 0 {
			// "Never" is represented as math.MaxInt64 Unix seconds, as
			// elsewhere in the codebase. Note that this Time value must not
			// be compared with After/Before in Go: it overflows the
			// seconds-since-year-1 representation and compares as the past.
			// Compare Unix() values instead.
			expires = time.Unix(math.MaxInt64, 0)
		} else {
			expires = time.Now().Add(time.Duration(expiresInSeconds) * time.Second)
		}

		token, err := tx.NewSharingToken(grainID, granted, note, expires)
		throw(err)
		return token
	})
}

func (c uiViewControllerImpl) MakeSharingToken(ctx context.Context, p external.UiView_Controller_makeSharingToken) error {
	return exn.Try0(func(throw exn.Thrower) {
		args := p.Args()
		wantList, err := args.Permissions()
		throw(err)
		want := make([]bool, wantList.Len())
		for i := range want {
			want[i] = wantList.At(i)
		}
		note, err := args.Note()
		throw(err)
		expiresInSeconds := args.ExpiresInSeconds()

		results, err := p.AllocResults()
		throw(err)
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(c.Session.Credential)
		throw(exc.WrapError("no account for credential", err))
		token, err := makeSharingToken(
			tx, accountID, c.GrainID, want, note, expiresInSeconds,
		)
		throw(err)
		throw(tx.Commit())
		throw(results.SetToken(token))
	})
}

func (c uiViewControllerImpl) ListSharingTokens(ctx context.Context, p external.UiView_Controller_listSharingTokens) error {
	return exn.Try0(func(throw exn.Thrower) {
		results, err := p.AllocResults()
		throw(err)
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(c.Session.Credential)
		throw(exc.WrapError("no account for credential", err))
		throw(requireGrainOwner(tx, accountID, c.GrainID))
		tokens, err := tx.SharingTokensForGrain(c.GrainID)
		throw(err)
		dst, err := results.NewTokens(int32(len(tokens)))
		throw(err)
		for i, token := range tokens {
			if err := setSharingTokenInfo(dst.At(i), token); err != nil {
				throw(err)
			}
		}
		throw(tx.Commit())
	})
}

func (c uiViewControllerImpl) RevokeSharingToken(ctx context.Context, p external.UiView_Controller_revokeSharingToken) error {
	return exn.Try0(func(throw exn.Thrower) {
		id, err := p.Args().Id()
		throw(err)
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(c.Session.Credential)
		throw(exc.WrapError("no account for credential", err))
		throw(requireGrainOwner(tx, accountID, c.GrainID))
		throw(tx.RevokeSharingToken(id))
		throw(tx.Commit())
	})
}

// debugLogSince reads the ring's lines newer than since after checking that
// the caller may administer the grain (owner or admin). It is the shared
// implementation behind GetDebugLog and the shell bridge's debug-log endpoint.
// Reading is side-effect free: the ring is not consumed, and a caller that
// passes the returned nextSeq as the next sinceSeq sees only new lines.
func (c uiViewControllerImpl) debugLogSince(ctx context.Context, since uint64) ([]logging.Line, uint64, error) {
	tx, err := c.DB.BeginWriteTx(ctx)
	if err != nil {
		return nil, 0, exc.WrapError("beginning transaction", err)
	}
	defer tx.Rollback()
	if err := authorizeGrainWrite(tx, c.Session.Credential, c.GrainID); err != nil {
		return nil, 0, err
	}
	if c.Server == nil {
		return nil, 0, errNoServer
	}
	lines, next := c.Server.logRing(c.GrainID).Lines(since)
	return lines, next, nil
}

// GetDebugLog returns the tail of the grain's in-memory output log. It is
// authorised like every other controller action (owner or admin); the app's
// output is not filtered, so anything the app prints is visible to whoever may
// administer the grain.
func (c uiViewControllerImpl) GetDebugLog(ctx context.Context, p external.UiView_Controller_getDebugLog) error {
	return exn.Try0(func(throw exn.Thrower) {
		lines, next, err := c.debugLogSince(ctx, p.Args().SinceSeq())
		throw(err)

		results, err := p.AllocResults()
		throw(err)
		dst, err := results.NewLines(int32(len(lines)))
		throw(err)
		for i, line := range lines {
			item := dst.At(i)
			item.SetSeq(line.Seq)
			if err := item.SetStream(line.Stream); err != nil {
				throw(err)
			}
			if !line.Time.IsZero() {
				item.SetTime(uint64(line.Time.UnixMilli()))
			}
			if err := item.SetText(line.Text); err != nil {
				throw(err)
			}
		}
		results.SetNextSeq(next)
	})
}

// usageSnapshot computes the grain's live cgroup usage and effective limits
// plus its measured disk usage after checking that the caller may administer
// the grain (owner or admin). It is shared by GetUsage and the shell bridge's
// usage endpoint; it never starts a container.
func (c uiViewControllerImpl) usageSnapshot(ctx context.Context) (cgroup.Usage, grainDiskStatus, error) {
	tx, err := c.DB.BeginWriteTx(ctx)
	if err != nil {
		return cgroup.Usage{}, grainDiskStatus{}, exc.WrapError("beginning transaction", err)
	}
	defer tx.Rollback()
	if err := authorizeGrainWrite(tx, c.Session.Credential, c.GrainID); err != nil {
		return cgroup.Usage{}, grainDiskStatus{}, err
	}
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return cgroup.Usage{}, grainDiskStatus{}, exc.WrapError("rolling back read", err)
	}
	if c.Server == nil {
		return cgroup.Usage{}, grainDiskStatus{}, errNoServer
	}
	usage, err := cgroup.ReadUsage(c.GrainID)
	if err != nil {
		c.Server.log.Warn("reading grain cgroup usage",
			"grainID", c.GrainID, "error", err)
		usage = cgroup.Usage{}
	}
	if !usage.Available {
		limits := resolveGrainLimits(c.DB, c.Server.settings, c.GrainID, c.Server.log)
		usage.MemoryMax, usage.CPUMaxQuota, usage.CPUMaxPeriod, usage.PidsMax =
			cgroup.LimitNumbers(limits)
	}
	disk, err := c.Server.grainDiskStatusFor(c.GrainID)
	if err != nil {
		c.Server.log.Warn("reading grain disk usage",
			"grainID", c.GrainID, "error", err)
		disk = grainDiskStatus{}
	}
	return usage, disk, nil
}

// GetUsage returns the grain's live cgroup v2 usage and effective limits
// (M6-05a R5) plus its measured disk usage and limit (M6-05b R4). It is
// authorised like getDebugLog (owner or admin). When cgroup v2 is unavailable
// the counters are zero and the limit fields carry the effective configured
// limits, so the shell can still show the limits in force without failing the
// call.
func (c uiViewControllerImpl) GetUsage(ctx context.Context, p external.UiView_Controller_getUsage) error {
	return exn.Try0(func(throw exn.Thrower) {
		usage, disk, err := c.usageSnapshot(ctx)
		throw(err)
		results, err := p.AllocResults()
		throw(err)
		out, err := results.NewUsage()
		throw(err)
		out.SetAvailable(usage.Available)
		out.SetMemoryCurrent(usage.MemoryCurrent)
		out.SetMemoryMax(usage.MemoryMax)
		out.SetCpuUsageUsec(usage.CPUUsageUsec)
		out.SetCpuMaxQuota(usage.CPUMaxQuota)
		out.SetCpuMaxPeriod(usage.CPUMaxPeriod)
		out.SetPidsCurrent(usage.PidsCurrent)
		out.SetPidsMax(usage.PidsMax)
		out.SetDiskUsedBytes(disk.UsedBytes)
		out.SetDiskQuotaBytes(disk.QuotaBytes)
		out.SetDiskOverQuota(disk.OverQuota)
		out.SetDiskQuotaEnforced(disk.Enforced)
		out.SetMemoryPeak(usage.MemoryPeak)
		out.SetMemoryAnon(usage.MemoryAnon)
		out.SetMemoryFile(usage.MemoryFile)
		out.SetMemoryKernel(usage.MemoryKernel)
		out.SetMemorySlab(usage.MemorySlab)
		out.SetMemorySock(usage.MemorySock)
		out.SetMemoryShmem(usage.MemoryShmem)
		out.SetMemoryEventsHigh(usage.MemoryEventsHigh)
		out.SetMemoryEventsMax(usage.MemoryEventsMax)
		out.SetMemoryEventsOom(usage.MemoryEventsOOM)
		out.SetMemoryEventsOomKill(usage.MemoryEventsOOMKill)
		if !usage.SampledAt.IsZero() {
			out.SetSampledAtMillis(uint64(usage.SampledAt.UnixMilli()))
		}
	})
}

func (c uiViewControllerImpl) Rename(ctx context.Context, p external.UiView_Controller_rename) error {
	return exn.Try0(func(throw exn.Thrower) {
		title, err := p.Args().Title()
		throw(err)
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		throw(renameGrain(tx, c.Session.Credential, c.GrainID, title))
		throw(tx.Commit())
	})
}

func (c uiViewControllerImpl) Trash(ctx context.Context, p external.UiView_Controller_trash) error {
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		throw(tx.TrashGrain(c.GrainID, time.Now()))
		throw(tx.Commit())
		// M17-16: a trashed grain is gone from the user's point of view, so
		// revoke every capability handed out for it right away.
		if c.Server != nil {
			c.Server.revokeCapabilities(capFilter{grainID: c.GrainID})
		}
		// Stop the container only after the row is committed, so a failed
		// transaction leaves a running grain intact. dropGrainData takes
		// the state lock itself and kills outside it; it also drops the
		// grain's debug log, which a trashed grain must not keep.
		if c.Server != nil {
			c.Server.dropGrainData(c.GrainID)
		}
	})
}

func (c uiViewControllerImpl) Restore(ctx context.Context, p external.UiView_Controller_restore) error {
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		throw(tx.RestoreGrain(c.GrainID))
		throw(tx.Commit())
		// The next request starts the container; do not spawn it eagerly.
	})
}

// DeletePermanently deletes the grain and all of its data. Authorization is
// checked in a short read transaction that is rolled back before any data is
// touched; the deletion itself (container, directory, rows) is purgeGrain, the
// same path the 30-day purge uses.
func (c uiViewControllerImpl) DeletePermanently(ctx context.Context, p external.UiView_Controller_deletePermanently) error {
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		// Nothing is written here; end the read transaction before the
		// deletion begins.
		throw(tx.Rollback())
		if c.Server == nil {
			// A controller built without the server cannot remove the
			// container or the directory. Only tests do this, and they
			// drive purgeGrain directly.
			throw(errNoServer)
		}
		throw(c.Server.purgeGrain(c.GrainID))
	})
}

// errNoServer is returned by lifecycle actions that need the running server
// but were built without one.
var errNoServer = errors.New("controller has no server")

// Restart stops the grain's container and drops its cached sessions. The next
// request starts a fresh container and session; the grain's data is untouched.
//
// The old process is waited for before returning, so a request that arrives
// right after a restart cannot race the old process for the sandbox directory.
// The wait happens outside the state lock (dropGrainRuntime kills outside it
// too).
func (c uiViewControllerImpl) Restart(ctx context.Context, p external.UiView_Controller_restart) error {
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		trashed, err := tx.GrainTrashed(c.GrainID)
		throw(err)
		// Nothing is written; release the read transaction before the
		// process is stopped.
		throw(tx.Rollback())
		if trashed {
			// A trashed grain has no business running: answer like any
			// other request for it (410) instead of spawning one.
			throw(ErrGrainTrashed)
		}
		if c.Server == nil {
			throw(errNoServer)
		}
		killed, had := c.Server.dropGrainRuntime(c.GrainID)
		c.Server.log.Info("restarting grain", "grain", c.GrainID, "wasRunning", had)
		if had {
			killed.Wait()
		}
	})
}

// grainPackageSwitcher is a seam for TestUpdateStopsContainerFirst: the test
// swaps it out to observe that the container is already gone when the package
// switch runs. Production always uses database.Tx.SetGrainPackage.
var grainPackageSwitcher = database.Tx.SetGrainPackage

// newestVisiblePackage returns the newest ready package for appID that the
// account may use, including packages signed with an app ID that the Sandstorm
// replacement table maps to the same canonical app (appids.Aliases).
// PackagesByAppIDs is ordered newest first; the first accessible one is the
// update target. Visibility follows M1-07: an admin may use every package,
// everyone else their own plus global rows.
func newestVisiblePackage(
	tx database.Tx,
	role types.Role,
	accountID types.AccountID,
	appID string,
) (database.Package, error) {
	pkgs, err := tx.PackagesByAppIDs(appids.Aliases(appID))
	if err != nil {
		return database.Package{}, err
	}
	for _, pkg := range pkgs {
		if !packageAccessibleTo(role, accountID, pkg) {
			continue
		}
		// The list query does not carry `ready`; an install that is still
		// unpacking must not become an update target.
		fresh, ready, err := tx.PackageByID(pkg.ID)
		if err != nil {
			return database.Package{}, err
		}
		if ready {
			return fresh, nil
		}
	}
	return database.Package{}, database.ErrNoSuchPackage
}

// UpdateApp switches the grain to the newest installed version of the same app
// that the caller can see, keeping the grain's var/ directory.
//
// Ordering: authorization and all database reads happen in a short
// transaction that is rolled back; the running container is then stopped and
// waited for, a backup is written, and only then is packageId changed. A
// failed backup leaves the grain on the old package (stopped; the next request
// restarts it), and no request can reach the new package while the database
// still says old, because the container and its sessions are gone first.
//
// This deviates from the step's R4 ("backup -> stop -> DB update") by stopping
// before the backup: a running app may be writing to var/, so a backup of a
// live sandbox is not a consistent snapshot. The backup remains the safety net
// and is written before any durable state change.
func (c uiViewControllerImpl) UpdateApp(ctx context.Context, p external.UiView_Controller_updateApp) error {
	return exn.Try0(func(throw exn.Thrower) {
		results, err := p.AllocResults()
		throw(err)
		ok, message, err := c.updateApp(ctx)
		throw(err)
		results.SetOk(ok)
		throw(results.SetMessage_(message))
	})
}

// updateApp is the shared implementation of UiView.Controller.updateApp and
// POST /shell/api/grains/{id}/update-app (M12-04). It returns the intentional
// refusal outcomes as ok=false with a message rather than an error.
func (c uiViewControllerImpl) updateApp(ctx context.Context) (ok bool, message string, err error) {
	err = exn.Try0(func(throw exn.Thrower) {
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		throw(authorizeGrainWrite(tx, c.Session.Credential, c.GrainID))
		trashed, err := tx.GrainTrashed(c.GrainID)
		throw(err)
		if trashed {
			throw(ErrGrainTrashed)
		}
		accountID, err := tx.CredentialAccount(c.Session.Credential)
		throw(err)
		role, err := tx.CredentialRole(c.Session.Credential)
		throw(err)
		appID, fromVersion, fromPackageID, err := tx.GrainAppInfo(c.GrainID)
		throw(err)
		if appID == "" {
			// Legacy imports and pre-M1-06 packages: no identity means no
			// way to tell which other package is "the same app".
			ok = false
			message = "this app has no recorded identity (a legacy import); it cannot be updated in place"
			return
		}

		target, err := newestVisiblePackage(tx, role, accountID, appID)
		switch {
		case errors.Is(err, database.ErrNoSuchPackage):
			ok = true
			message = "already up to date"
			return
		case err != nil:
			throw(err)
		}
		if target.ID == fromPackageID || target.AppVersion <= fromVersion {
			ok = true
			message = "already up to date"
			return
		}
		if target.MinUpgradableAppVersion > fromVersion {
			ok = false
			message = fmt.Sprintf(
				"cannot upgrade from v%d to v%d: version %d requires at least v%d",
				fromVersion, target.AppVersion, target.AppVersion,
				target.MinUpgradableAppVersion,
			)
			return
		}

		info, err := tx.GrainInfo(c.GrainID)
		throw(err)
		metaBytes, err := encodeGrainBackupMetadata(tx, info)
		throw(err)
		// Nothing is written; release the read transaction before stopping
		// the process and copying the sandbox.
		throw(tx.Rollback())

		if c.Server == nil {
			throw(errNoServer)
		}

		// Stop first, so the backup is a consistent snapshot and so no
		// request can start the old package after we have switched.
		killed, had := c.Server.dropGrainRuntime(c.GrainID)
		if had {
			killed.Wait()
		}

		sandboxDir := filepath.Join(c.Server.grainsDir(), string(c.GrainID), "sandbox")
		stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
		backupPath := filepath.Join(c.Server.backupsDir(), string(c.GrainID)+"-"+stamp+".zip")
		if err := writeGrainBackupToFile(backupPath, metaBytes, sandboxDir); err != nil {
			c.Server.log.Error(
				"grain update: writing backup failed; leaving the grain on the old version",
				"grain", c.GrainID,
				"fromPackage", fromPackageID,
				"toPackage", target.ID,
				"error", err,
			)
			throw(exc.WrapError("writing grain backup", err))
		}

		writeTx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer writeTx.Rollback()
		throw(grainPackageSwitcher(writeTx, c.GrainID, target.ID))
		throw(writeTx.Commit())

		c.Server.log.Info("updated grain app",
			"grain", c.GrainID,
			"fromVersion", fromVersion,
			"toVersion", target.AppVersion,
			"fromPackage", fromPackageID,
			"toPackage", target.ID,
			"backup", backupPath,
		)
		ok = true
		message = fmt.Sprintf(
			"updated from v%d to v%d", fromVersion, target.AppVersion,
		)
	})
	return ok, message, err
}

// addNamedGrant records a named grant from the caller to grantee inside tx.
// The caller must own the grain or hold the admin role (authorizeGrainWrite);
// a grantee therefore cannot re-grant. The account must already exist: sharing
// with an unknown address errors instead of creating an account as a side
// effect. The requested permission bits are stored exactly as given (M2-04
// decision 4: only the owner or an admin may call this). It is shared by the
// capnp AddGrant method and the shell bridge's grant endpoint; the caller
// commits.
func addNamedGrant(
	tx database.Tx,
	cred types.Credential,
	grainID types.GrainID,
	grantee string,
	perms []bool,
	note string,
) error {
	if err := authorizeGrainWrite(tx, cred, grainID); err != nil {
		return err
	}
	accountID, err := tx.CredentialAccount(cred)
	if err != nil {
		return err
	}
	granteeID := types.AccountID(grantee)
	if _, err := tx.AccountByID(granteeID); err != nil {
		if errors.Is(err, database.ErrNoSuchAccount) {
			return fmt.Errorf("%w: %q", database.ErrNoSuchAccount, grantee)
		}
		return err
	}
	// M3-08: the grain owner's organization may disallow sharing with
	// anyone outside it. This applies to admins too: the policy belongs to
	// the grain, not to the caller.
	owner, err := tx.GrainOwner(grainID)
	if err != nil {
		return err
	}
	if err := canCollaborate(tx, owner, granteeID); err != nil {
		return err
	}
	return tx.AddGrant(database.Grant{
		GrainID:     grainID,
		GranteeID:   granteeID,
		GrantorID:   accountID,
		Permissions: perms,
		Note:        note,
		CreatedAt:   time.Now(),
	})
}

// AddGrant records a named grant from the caller to grantee. The caller must
// own the grain or hold the admin role (authorizeGrainWrite); a grantee
// therefore cannot re-grant. The account must already exist: sharing with an
// unknown address errors instead of creating an account as a side effect.
func (c uiViewControllerImpl) AddGrant(ctx context.Context, p external.UiView_Controller_addGrant) error {
	return exn.Try0(func(throw exn.Thrower) {
		args := p.Args()
		grantee, err := args.Grantee()
		throw(err)
		note, err := args.Note()
		throw(err)
		permList, err := args.Permissions()
		throw(err)
		perms := make([]bool, permList.Len())
		for i := range perms {
			perms[i] = permList.At(i)
		}

		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		throw(addNamedGrant(tx, c.Session.Credential, c.GrainID, grantee, perms, note))
		throw(tx.Commit())
	})
}

// grantWithAccount is one listed named grant together with the grantee's
// account summary. A grantee whose account row is gone keeps a zero Account,
// matching the capnp listing's empty displayName/handle.
type grantWithAccount struct {
	Grant   database.Grant
	Account database.AccountSummary
}

// listNamedGrants returns every named grant on the grain with its grantee
// summary. The owner and admins may read the list (the same rule that governs
// adding and removing). It is shared by the capnp ListGrants method and the
// shell bridge's grants endpoint.
func listNamedGrants(
	tx database.Tx,
	cred types.Credential,
	grainID types.GrainID,
) ([]grantWithAccount, error) {
	if err := authorizeGrainWrite(tx, cred, grainID); err != nil {
		return nil, err
	}
	grants, err := tx.GrantsForGrain(grainID)
	if err != nil {
		return nil, err
	}
	out := make([]grantWithAccount, len(grants))
	for i, g := range grants {
		acct, err := tx.AccountByID(g.GranteeID)
		if err != nil && !errors.Is(err, database.ErrNoSuchAccount) {
			return nil, err
		}
		out[i] = grantWithAccount{Grant: g, Account: acct}
	}
	return out, nil
}

// ListGrants lists every named grant on the grain. The owner and admins may
// read it (the same rule that governs adding and removing).
func (c uiViewControllerImpl) ListGrants(ctx context.Context, p external.UiView_Controller_listGrants) error {
	return exn.Try0(func(throw exn.Thrower) {
		results, err := p.AllocResults()
		throw(err)
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		grants, err := listNamedGrants(tx, c.Session.Credential, c.GrainID)
		throw(err)
		dst, err := results.NewGrants(int32(len(grants)))
		throw(err)
		for i, entry := range grants {
			g := entry.Grant
			acct := entry.Account
			item := dst.At(i)
			throw(item.SetAccountId(string(g.GranteeID)))
			throw(item.SetDisplayName(acct.DisplayName))
			throw(item.SetHandle(acct.Handle))
			perms, err := item.NewPermissions(int32(len(g.Permissions)))
			throw(err)
			for j, granted := range g.Permissions {
				perms.Set(j, granted)
			}
			throw(item.SetNote(g.Note))
			if !g.CreatedAt.IsZero() {
				item.SetCreated(uint64(g.CreatedAt.Unix()))
			}
			throw(item.SetGrantorId(string(g.GrantorID)))
		}
		throw(tx.Commit())
	})
}

// removeNamedGrant deletes the caller's own grant to grantee inside tx. Grants
// made by another grantor on the same grain are left alone, so two grantors
// can revoke independently; idempotent. Shared by the capnp RemoveGrant method
// and the shell bridge's remove endpoint; the caller commits.
func removeNamedGrant(
	tx database.Tx,
	cred types.Credential,
	grainID types.GrainID,
	grantee string,
) error {
	if err := authorizeGrainWrite(tx, cred, grainID); err != nil {
		return err
	}
	accountID, err := tx.CredentialAccount(cred)
	if err != nil {
		return err
	}
	return tx.RemoveGrant(grainID, types.AccountID(grantee), accountID)
}

// RemoveGrant deletes the caller's own grant to grantee. Grants made by
// another grantor on the same grain are left alone, so two grantors can revoke
// independently; idempotent.
func (c uiViewControllerImpl) RemoveGrant(ctx context.Context, p external.UiView_Controller_removeGrant) error {
	return exn.Try0(func(throw exn.Thrower) {
		grantee, err := p.Args().Grantee()
		throw(err)
		tx, err := c.DB.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		throw(removeNamedGrant(tx, c.Session.Credential, c.GrainID, grantee))
		throw(tx.Commit())
		// M17-16: the removed grantee's open capabilities on this grain stop
		// working on their next call (the owner and other users are not
		// matched by the filter).
		if c.Server != nil {
			c.Server.revokeCapabilities(capFilter{
				grainID:   c.GrainID,
				accountID: types.AccountID(grantee),
			})
		}
	})
}

// listCapabilities is the shared implementation behind ListCapabilities and
// the shell bridge's capabilities endpoint.
func (c uiViewControllerImpl) listCapabilities(ctx context.Context) ([]powerbox.OfferedCapability, []database.SavedCapability, error) {
	tx, err := c.DB.BeginWriteTx(ctx)
	if err != nil {
		return nil, nil, exc.WrapError("beginning transaction", err)
	}
	defer tx.Rollback()
	if err := authorizeGrainWrite(tx, c.Session.Credential, c.GrainID); err != nil {
		return nil, nil, err
	}
	offered := offeredCapabilities(tx, c.GrainID)
	saved, err := tx.GrainSavedCapabilities(c.GrainID)
	if err != nil {
		return nil, nil, err
	}
	return offered, saved, nil
}

// ListCapabilities returns the grain's offered capability descriptors (decoded
// from its cached ViewInfo) and its saved capabilities (M8-02 R3/R4). Both
// lists are safe for the browser: no full token, no object id, and no
// arbitrary app pointer is ever copied into the response.
func (c uiViewControllerImpl) ListCapabilities(ctx context.Context, p external.UiView_Controller_listCapabilities) error {
	return exn.Try0(func(throw exn.Thrower) {
		offered, saved, err := c.listCapabilities(ctx)
		throw(err)

		res, err := p.AllocResults()
		throw(err)
		offeredList, err := res.NewOffered(int32(len(offered)))
		throw(err)
		for i, oc := range offered {
			item := offeredList.At(i)
			throw(item.SetQuality(oc.Quality))
			tags, err := item.NewTags(int32(len(oc.Tags)))
			throw(err)
			for j, tag := range oc.Tags {
				slot := tags.At(j)
				throw(slot.SetId(tag.ID))
				throw(slot.SetInterfaceName(tag.InterfaceName))
				throw(slot.SetCanonicalUrl(tag.CanonicalURL))
				throw(slot.SetAuthentication(tag.Authentication))
				slot.SetOauthRequired(tag.OAuthRequired)
				if len(tag.OAuthScopes) > 0 {
					scopes, err := slot.NewOauthScopes(int32(len(tag.OAuthScopes)))
					throw(err)
					for k, scope := range tag.OAuthScopes {
						throw(scopes.Set(k, scope))
					}
				}
				slot.SetUnreadable(tag.Unreadable)
			}
		}
		savedList, err := res.NewSaved(int32(len(saved)))
		throw(err)
		for i, row := range saved {
			item := savedList.At(i)
			throw(item.SetTokenHashPrefix(append([]byte(nil), row.TokenHashPrefix...)))
			throw(item.SetLabel(foldCapabilityLabel(row.Label)))
			throw(item.SetKind(savedCapabilityKind(row)))
			if !row.CreatedAt.IsZero() {
				item.SetCreated(uint64(row.CreatedAt.Unix()))
			}
			throw(item.SetProviderGrainId(string(row.GrainID)))
			// Saved object refs carry no role assignment in Tempest, so the
			// role summary stays empty (see SavedCapabilityInfo.providerRole).
			throw(item.SetProviderRole(""))
		}
	})
}

// capabilityRevokeResult is the outcome of revoking one saved capability by a
// prefix of its token hash. It mirrors the capnp result so the controller
// method and the shell bridge classify intentional refusals identically.
type capabilityRevokeResult struct {
	Ok      bool
	Message string
}

// revokeCapability is the shared implementation behind RevokeCapability and
// the shell bridge's revoke endpoint. It deletes one of the grain's saved
// sturdyRefs named by prefix, writes a capability.revoke audit row in the same
// transaction, and tells the app once the committed delete left no references
// to the object.
func (c uiViewControllerImpl) revokeCapability(ctx context.Context, prefix []byte) (capabilityRevokeResult, error) {
	if len(prefix) == 0 || len(prefix) > 32 {
		return capabilityRevokeResult{
			Ok:      false,
			Message: "invalid capability identifier",
		}, nil
	}

	tx, err := c.DB.BeginWriteTx(ctx)
	if err != nil {
		return capabilityRevokeResult{}, exc.WrapError("beginning transaction", err)
	}
	defer tx.Rollback()
	if err := authorizeGrainWrite(tx, c.Session.Credential, c.GrainID); err != nil {
		return capabilityRevokeResult{}, err
	}
	trashed, err := tx.GrainTrashed(c.GrainID)
	if err != nil {
		return capabilityRevokeResult{}, exc.WrapError("checking trashed grain", err)
	}
	if trashed {
		return capabilityRevokeResult{}, ErrGrainTrashed
	}
	actor, err := tx.CredentialAccount(c.Session.Credential)
	if err != nil {
		return capabilityRevokeResult{}, exc.WrapError("no account for credential", err)
	}

	ref, deleted, err := tx.DeleteGrainRefByHashPrefix(c.GrainID, prefix)
	if errors.Is(err, database.ErrAmbiguousCapabilityPrefix) {
		return capabilityRevokeResult{
			Ok:      false,
			Message: "capability identifier is ambiguous; refusing to guess which capability to revoke",
		}, nil
	}
	if err != nil {
		return capabilityRevokeResult{}, err
	}
	if !deleted {
		return capabilityRevokeResult{Ok: true, Message: "the capability was already gone"}, nil
	}

	// Count the remaining references in the same transaction, like
	// SandstormApi.drop/deleted (M4-03b): a separate transaction lets a
	// concurrent drop/revoke both believe they were last. A cross-grain
	// attachment row names the source grain in grainId, and that is the
	// grain whose object the count refers to (M17-13).
	last := false
	sourceGrain := ref.GrainID
	if sourceGrain == "" {
		sourceGrain = c.GrainID
	}
	if ref.ObjectID.IsValid() {
		n, err := tx.CountRefsToObject(sourceGrain, ref.ObjectID)
		if err != nil {
			return capabilityRevokeResult{}, err
		}
		last = n == 0
	}

	detail := fmt.Sprintf("prefix=%x label=%s", prefix, foldCapabilityLabel(ref.Label))
	if c.Server != nil {
		if err := c.Server.writeAudit(tx, actor, auditActionCapabilityRevoke, string(c.GrainID), detail); err != nil {
			return capabilityRevokeResult{}, err
		}
	} else {
		if err := tx.WriteAudit(database.AuditEntry{
			At:     time.Now(),
			Actor:  actor,
			Action: auditActionCapabilityRevoke,
			Target: string(c.GrainID),
			Detail: detail,
		}); err != nil {
			return capabilityRevokeResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return capabilityRevokeResult{}, err
	}

	// M17-16: the stored row is gone, so a capability restored for this
	// object on an open connection must fail on its next call.
	if c.Server != nil && ref.ObjectID.IsValid() {
		if key := objectIDKey(ref.ObjectID); key != "" {
			c.Server.revokeCapabilities(capFilter{grainID: sourceGrain, objectID: key})
		}
	}

	if last && c.Server != nil {
		// Advisory and outside the transaction, like M4-03b; a failure
		// to notify the app must not undo a committed revocation. Tell the
		// source grain (which owns the object), not necessarily the grain
		// whose controller performed the revocation.
		if err := c.Server.notifyDroppedObject(ctx, sourceGrain, ref.ObjectID); err != nil {
			c.Server.log.Warn("revokeCapability: MainView.drop failed",
				"grainId", string(sourceGrain), "err", err)
		}
	}
	return capabilityRevokeResult{Ok: true, Message: "capability revoked"}, nil
}

// RevokeCapability deletes one of the grain's saved sturdyRefs, named by a
// prefix of its token hash (M8-02 R5). The row is deleted in a transaction
// together with a capability.revoke audit row; MainView.drop is called after
// commit only when no reference to the object remains (keyring views count as
// references). Ambiguous prefixes are refused without deleting anything, and
// a prefix that matches nothing is an idempotent success.
func (c uiViewControllerImpl) RevokeCapability(ctx context.Context, p external.UiView_Controller_revokeCapability) error {
	return exn.Try0(func(throw exn.Thrower) {
		prefix, err := p.Args().TokenHashPrefix()
		throw(err)
		prefix = append([]byte(nil), prefix...)
		res, err := c.revokeCapability(ctx, prefix)
		throw(err)
		results, err := p.AllocResults()
		throw(err)
		results.SetOk(res.Ok)
		throw(results.SetMessage_(res.Message))
	})
}
