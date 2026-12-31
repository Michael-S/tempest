package servermain

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"sort"
	"strings"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	cpserver "capnproto.org/go/capnp/v3/server"
	"zenhack.net/go/tempest/capnp/collection"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/capnp/system"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/pkg/exp/util/assign"
	"zenhack.net/go/util"
	"zenhack.net/go/util/exn"
)

var ErrNotLoggedIn = errors.New("you are not logged in")

// ErrSharingLinkInvalid is returned when a share link cannot be redeemed
// because its sturdyRef is unknown, expired, or revoked. All three look the
// same to the recipient on purpose: the token is the only key we have, so
// revealing which case it was would tell a guesser whether they had found a
// real link.
var ErrSharingLinkInvalid = errors.New("this link has expired or been revoked")

type externalApiImpl struct {
	server       *server
	userSession  session.UserSession
	sessionStore session.Store

	// subs is this connection's event subscriptions (M4-04b). nil on a
	// connection that never calls events(); server.go wires it when the
	// websocket upgrade succeeds.
	subs *connSubs

	// locale is the locale negotiated from the websocket handshake request
	// (M7-03a); GetSessions reports it so the shell can load its catalog.
	locale string
}

func (api externalApiImpl) GetSessions(ctx context.Context, p external.ExternalApi_getSessions) error {
	// A caller with no credential at all has no cookie and no identity; a
	// guest identity (M2-05) is a real credential and gets a visitor session.
	if api.userSession.Credential.Type == "" {
		return ErrNotLoggedIn
	}
	return exn.Try0(func(throw exn.Thrower) {
		results, err := p.AllocResults()
		throw(err)
		p.Go()

		// M5-07: demo mode banner text and reset interval for the shell. Read
		// before opening the transaction below: the layered settings source
		// queries the database, and an in-memory SQLite test database gives
		// a second connection its own empty schema.
		bannerText, resetInterval := demoBannerInfo(api.server.settings)
		offlineMode := api.server.offlineModeEnabled()

		tx, err := api.server.db.BeginTx(ctx)
		throw(err)
		defer tx.Rollback()
		role, err := tx.CredentialRole(api.userSession.Credential)
		throw(err)

		// Every known account is at least a visitor, so the visitor session
		// is always present. The user session is absent for visitors; the
		// shell must check for that rather than calling a null capability.
		visitor := visitorSessionImpl{
			externalApiImpl: api,
		}
		_ = results.SetVisitor(external.VisitorSession_ServerToClient(visitor))

		if role.Encompasses(types.RoleUser) {
			user := userSessionImpl{visitor: visitor}
			_ = results.SetUser(external.UserSession_ServerToClient(user))
		}

		results.SetIsAdmin(role.Encompasses(types.RoleAdmin))
		results.SetIsAnonymous(api.userSession.IsAnonymous())
		_ = results.SetDemoBannerText(bannerText)
		_ = results.SetDemoResetInterval(resetInterval)
		results.SetOfflineMode(offlineMode)
		_ = results.SetLocale(api.locale)

		// M3-09: admin is a capability, not just a flag. It is set only for
		// admins, and adminSessionImpl re-checks the role on every call.
		if role.Encompasses(types.RoleAdmin) {
			_ = results.SetAdmin(external.AdminSession_ServerToClient(
				adminSessionImpl{api: api},
			))
		}
	})
}

func (api externalApiImpl) Restore(ctx context.Context, p external.ExternalApi_restore) error {
	p.Go()
	return exn.Try0(func(throw exn.Thrower) {
		// Restoring a system object other than a share link is harmless,
		// but redeeming a link attaches a grant to the caller's account.
		// A guest identity (M2-05) is minted before the shell calls
		// Restore, so an anonymous credential is a real account; only a
		// caller with no credential at all is still refused, because
		// CredentialAccount would invent an account for an empty
		// credential outside the rate limiter.
		if api.userSession.Credential.Type == "" {
			throw(ErrNotLoggedIn)
		}
		token, err := p.Args().SturdyRef()
		throw(err)
		results, err := p.AllocResults()
		throw(err)
		tx, err := api.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(api.userSession.Credential)
		throw(exc.WrapError("no account for credential", err))
		redeemed, err := api.server.redeemShareLink(
			ctx, tx, api.userSession, accountID, token,
		)
		throw(err)
		info := redeemed.Grain

		_, seg := capnp.NewMultiSegmentMessage(nil)
		kv, err := utilcp.NewKeyValue(seg)
		throw(err)
		key, err := capnp.NewText(seg, string(info.ID))
		throw(err)
		throw(kv.SetKey(key.ToPtr()))
		view, err := external.NewUiView(seg)
		throw(err)
		throw(view.SetTitle(info.Title))
		throw(setUiViewViewInfo(tx, info.ID, view))
		throw(view.SetSessionToken(redeemed.DTO.SessionToken))
		// The view host is a pure function of the grain ID; the shell adds
		// the "ui-" prefix. A stable host keeps the grain session cookie
		// valid across keyring syncs.
		throw(view.SetSubdomain(string(info.ID)))
		throw(view.SetController(external.UiView_Controller_ServerToClient(uiViewControllerImpl{
			GrainID: info.ID,
			Session: api.userSession,
			DB:      api.server.db,
			Server:  api.server,
		})))
		throw(kv.SetValue(view.ToPtr()))
		// Commit before returning the capability: the grant is the point of
		// the redemption, and the view was built by reads through this
		// transaction.
		throw(tx.Commit())
		api.server.log.Info("share link redeemed",
			"grain", string(info.ID),
			"account", string(accountID),
			"permissions", len(redeemed.Permissions),
		)
		throw(results.SetCap(capnp.Client(assign.FixedGetter(kv.ToPtr()))))
	})
}

// redeemedShareLink is the result of redeeming one share link inside an open
// transaction: the grain row, the permissions attached to the caller's
// keyring, and the shell snapshot entry for the grain (a fresh grain session
// token, cached ViewInfo and update state).
type redeemedShareLink struct {
	Grain       database.GrainInfo
	Permissions []bool
	DTO         shellGrainDTO
}

// redeemShareLink performs the sharing-token branch of ExternalApi.Restore
// inside tx: it resolves token, enforces the grain owner's outside-
// collaboration policy (marking LoginRequired for a guest), attaches the
// token's permission set to the caller's keyring and builds the shell grain
// DTO. It is shared by the capnp Restore method and the shell bridge's
// /shell/api/share-links/redeem endpoint. It does not commit: the caller
// commits before returning anything to the client.
func (s *server) redeemShareLink(
	ctx context.Context,
	tx database.Tx,
	sess session.UserSession,
	accountID types.AccountID,
	token []byte,
) (redeemedShareLink, error) {
	v, err := tx.RestoreSturdyRef(database.SturdyRefKey{
		Token:     token,
		OwnerType: "external-api",
	})
	if errors.Is(err, sql.ErrNoRows) {
		// Unknown, expired and revoked all land here: RestoreSturdyRef
		// filters on `expires > now`, and a revoke deletes the row.
		return redeemedShareLink{}, ErrSharingLinkInvalid
	}
	if err != nil {
		return redeemedShareLink{}, err
	}
	if v.GrainID != "" {
		return redeemedShareLink{}, errors.New("ExternalApi.restore() only restores system objects (share links); non-system objects are not supported")
	}
	oid := system.SystemObjectId(v.ObjectID)
	if oid.Which() != system.SystemObjectId_Which_sharingToken {
		return redeemedShareLink{}, fmt.Errorf("Restore not supported on system objects of type %v", oid.Which())
	}
	st := oid.SharingToken()
	id, err := st.GrainId()
	if err != nil {
		return redeemedShareLink{}, err
	}
	permList, err := st.Permissions()
	if err != nil {
		return redeemedShareLink{}, err
	}
	// Pass the token's slice exactly, even when every bit is false:
	// AttachGrain(nil) stores an empty permission string, which
	// AccountGrainPermissions reports as "no grant at all" (M0-04).
	perms := make([]bool, permList.Len())
	for i := range perms {
		perms[i] = permList.At(i)
	}
	grainID := types.GrainID(id)

	// M3-08: a link is a bearer credential, so the policy is enforced here,
	// on the server, not only in the UI. The grain owner's organization
	// disallows outside collaboration and the redeemer is not one of its
	// members -> refuse. A guest identity is never a member; it gets an
	// explicit "log in to continue" message so the prompt is actionable.
	grainOwner, err := tx.GrainOwner(grainID)
	if err != nil {
		return redeemedShareLink{}, err
	}
	if err := canCollaborate(tx, grainOwner, accountID); err != nil {
		var outside *OutsideCollaborationError
		if sess.IsAnonymous() && errors.As(err, &outside) {
			outside.LoginRequired = true
		}
		return redeemedShareLink{}, err
	}

	// Attach-on-redeem: the recipient's grant is the token's permission set.
	// The upsert unions with any grant they already hold (a second link, or
	// an invite), and reuses their existing sturdyRef rather than minting one
	// per redemption.
	if err := tx.AccountKeyring(accountID).AttachGrain(grainID, perms); err != nil {
		return redeemedShareLink{}, err
	}
	info, err := tx.GrainInfo(grainID)
	if err != nil {
		return redeemedShareLink{}, err
	}
	updates, err := tx.UpdatableGrains(accountID)
	if err != nil {
		return redeemedShareLink{}, err
	}
	updatesByGrain := make(map[types.GrainID]database.GrainUpdate, len(updates))
	for _, update := range updates {
		if update.GrainID == grainID {
			updatesByGrain[grainID] = update
		}
	}
	dtos, err := s.shellGrainDTOs(
		tx, sess, accountID,
		[]database.UiViewInfo{{Grain: info}},
		updatesByGrain,
	)
	if err != nil {
		return redeemedShareLink{}, err
	}
	if len(dtos) != 1 {
		return redeemedShareLink{}, errors.New("redeeming share link: snapshot builder returned no grain")
	}
	return redeemedShareLink{
		Grain:       info,
		Permissions: perms,
		DTO:         dtos[0],
	}, nil
}

func (api externalApiImpl) Authenticator(ctx context.Context, p external.ExternalApi_authenticator) error {
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	_ = results.SetAuthenticator(external.Authenticator_ServerToClient(authenticatorImpl{
		api: api,
	}))
	return nil
}

type authenticatorImpl struct {
	api externalApiImpl
}

// sanitizeEmailLoginAddress validates an address supplied over the
// Authenticator capability before it is stored in the login token and
// interpolated into the magic-link mail (M6-06 triage). The value must
// be a bare RFC 5322 address with no display name or control characters, so
// it cannot inject a header (CR/LF) or an extra recipient into the To: header
// or SMTP envelope built by SendEmailAuthToken.
func sanitizeEmailLoginAddress(raw string) (string, error) {
	if raw == "" || len(raw) > 320 {
		return "", errors.New("invalid email address")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", errors.New("invalid email address")
		}
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil || addr.Name != "" || addr.Address != raw {
		return "", errors.New("invalid email address")
	}
	return addr.Address, nil
}

func (a authenticatorImpl) SendEmailAuthToken(ctx context.Context, p external.Authenticator_sendEmailAuthToken) error {
	return exn.Try0(func(throw exn.Thrower) {
		addr, err := p.Args().Address()
		throw(err)
		if err := a.api.server.sendEmailAuthToken(ctx, addr, sessionRateKey(a.api.userSession)); err != nil {
			throw(exc.New(exc.Failed, "Authenticator.sendEmailAuthToken", err.Error()))
		}
	})
}

// setUiViewViewInfo copies the grain's cached ViewInfo into view, if the
// grain has been opened at least once (the cache is written when a UI session
// boots, see getWebSession, and when a grain is created, see pkgController.Create).
// It never starts a container, and leaves the field empty if there is no
// cached value.
func setUiViewViewInfo(tx database.Tx, grainID types.GrainID, view external.UiView) error {
	viewInfo, ok, err := tx.GrainViewInfo(grainID)
	if err != nil {
		return err
	}
	if !ok {
		// An empty permission list must be distinguishable from "the app
		// declares none": the sharing UI says something different in each
		// case.
		view.SetViewInfoKnown(false)
		return nil
	}
	view.SetViewInfoKnown(true)
	return view.SetViewInfo(viewInfo)
}

// cacheGrainViewInfo asks an already-running main view for its ViewInfo and
// stores it in the grain row, so the sharing UI can show the app's permissions
// before the grain has been opened. It never starts a container.
//
// If into is valid, the ViewInfo is copied into it as well (SetViewInfo copies,
// so nothing keeps pointing into the response message). The plain DTO returned
// for the shell bridge is built while the response message is still alive. A
// failure to reach the app is reported to the caller, which decides whether it
// is fatal: at grain creation it is not, because the grain exists and
// getWebSession retries the write on the first web request.
func cacheGrainViewInfo(
	ctx context.Context,
	db database.DB,
	grainID types.GrainID,
	mainView grain.MainView,
	into external.UiView,
) (shellViewInfoDTO, bool, error) {
	var dto shellViewInfoDTO
	known := false
	err := exn.Try0(func(throw exn.Thrower) {
		viewInfoFut, rel := mainView.GetViewInfo(ctx, nil)
		defer rel()
		viewInfo, err := viewInfoFut.Struct()
		throw(err)

		// The future's message is released when this function returns, so
		// both copies must happen before that; SetViewInfo copies the data.
		dto, err = shellViewInfoFromCapnp(viewInfo)
		known = true
		throw(err)

		tx, err := db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		throw(tx.SetGrainViewInfo(string(grainID), viewInfo))
		throw(tx.Commit())

		if capnp.Struct(into).IsValid() {
			into.SetViewInfoKnown(true)
			throw(into.SetViewInfo(viewInfo))
		}
	})
	if err != nil {
		return shellViewInfoDTO{}, false, err
	}
	return dto, known, nil
}

type visitorSessionImpl struct {
	externalApiImpl
}

func (s visitorSessionImpl) Views(ctx context.Context, p external.VisitorSession_views) error {
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	return res.SetViews(external.UiView_Keyring_ServerToClient(viewsPuller{
		externalApiImpl: s.externalApiImpl,
	}))
}

func (s visitorSessionImpl) TrashedViews(ctx context.Context, p external.VisitorSession_trashedViews) error {
	res, err := p.AllocResults()
	if err != nil {
		return err
	}
	return res.SetViews(external.UiView_Keyring_ServerToClient(viewsPuller{
		externalApiImpl: s.externalApiImpl,
		trashed:         true,
	}))
}

type viewsPuller struct {
	externalApiImpl

	// trashed selects AllTrashedViews instead of AllUiViews; the shell gets
	// one puller for each list and syncs them separately.
	trashed bool
}

func (viewsPuller) Key(ctx context.Context, p collection.Puller_key) error {
	return capnp.Unimplemented("not implemented")
}

func (vp viewsPuller) Sync(ctx context.Context, p collection.Puller_sync) error {
	into := p.Args().Into()
	p.Go()
	return exn.Try0(func(throw exn.Thrower) {
		// TODO(cleanup): update our wrapper to support one-off queries without having to
		// create a whole transaction; this is too much boilerplate.
		tx, err := vp.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(vp.userSession.Credential)
		throw(err)
		keyring := tx.AccountKeyring(accountID)
		var info []database.UiViewInfo
		if vp.trashed {
			info, err = keyring.AllTrashedViews()
		} else {
			info, err = keyring.AllUiViews()
		}
		throw(err)

		// One bulk query for the whole keyring: the shell gets each
		// grain's update state with the sync, instead of a round trip
		// per grain.
		updates, err := tx.UpdatableGrains(accountID)
		throw(err)
		updatesByGrain := make(map[types.GrainID]database.GrainUpdate, len(updates))
		for _, update := range updates {
			updatesByGrain[update.GrainID] = update
		}

		throw(into.Clear(ctx, nil))
		for _, uiViewInfo := range info {
			throw(into.Upsert(ctx, func(p utilcp.KeyValue) error {
				key, err := capnp.NewText(p.Segment(), string(uiViewInfo.Grain.ID))
				throw(err)
				_ = p.SetKey(key.ToPtr())
				g, err := external.NewUiView(p.Segment())
				throw(err)
				_ = g.SetTitle(uiViewInfo.Grain.Title)
				throw(setUiViewViewInfo(tx, uiViewInfo.Grain.ID, g))
				if update, ok := updatesByGrain[uiViewInfo.Grain.ID]; ok {
					g.SetAppVersion(update.FromVersion)
					g.SetUpdateAvailable(true)
					g.SetUpdateAppVersion(update.ToVersion)
					g.SetUpdateUpgradable(update.Upgradable)
				}
				sessionToken, err := session.GrainSession{
					GrainID:   uiViewInfo.Grain.ID,
					SessionID: vp.userSession.SessionID,
					AccountID: string(accountID),
				}.Seal(vp.sessionStore)
				throw(err)
				_ = g.SetSessionToken(sessionToken)
				_ = g.SetSubdomain(string(uiViewInfo.Grain.ID))
				_ = g.SetController(external.UiView_Controller_ServerToClient(uiViewControllerImpl{
					GrainID: uiViewInfo.Grain.ID,
					Session: vp.userSession,
					DB:      vp.server.db,
					Server:  vp.server,
				}))
				_ = p.SetValue(g.ToPtr())
				return nil
			}))
		}
		// Commit only after the views are built: building each view reads
		// the grain's cached ViewInfo through the same transaction.
		throw(tx.Commit())
		fut, rel := into.Ready(ctx, nil)
		defer rel()
		throw(into.WaitStreaming())
		_, err = fut.Struct()
		throw(err)
	})
}

func (vp viewsPuller) Attach(ctx context.Context, p external.UiView_Keyring_attach) error {
	arg := p.Args().Controller()
	snapshot := capnp.Client(arg).Snapshot()
	defer snapshot.Release()
	brand := snapshot.Brand()
	srv, ok := cpserver.IsServer(brand)
	if !ok {
		return fmt.Errorf("not a server-side view controller (brand is type %T)", brand.Value)
	}
	ctrl, ok := srv.(uiViewControllerImpl)
	if !ok {
		return fmt.Errorf("not a view controller impl (type %T)", srv)
	}
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := vp.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(ctrl.Session.Credential)
		throw(err)
		keyring := tx.AccountKeyring(accountID)
		// The grant's permissions are attached by ExternalApi.restore (the
		// share link's token bits, M2-03) before the shell calls attach(),
		// so this is an idempotent re-attach for the common redemption
		// path. The RPC does not carry permissions, so it can only union
		// the empty set; it must never overwrite an existing grant.
		throw(keyring.AttachGrain(ctrl.GrainID, nil))
		throw(tx.Commit())
	})
}

func (s userSessionImpl) ListPackages(ctx context.Context, p external.UserSession_listPackages) error {
	// TODO: too much boilerplate in common with ListGrains; factor some of this out.
	p.Go()
	into := p.Args().Into()
	return exn.Try0(func(throw exn.Thrower) {
		tx, err := s.visitor.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		dbPkgs, err := tx.CredentialPackages(s.visitor.userSession.Credential)
		throw(err)
		throw(tx.Commit())

		throw(into.Clear(ctx, nil))
		for _, dbPkg := range dbPkgs {
			throw(into.Upsert(ctx, func(p utilcp.KeyValue) error {
				key, err := capnp.NewText(p.Segment(), string(dbPkg.ID))
				throw(err)
				_ = p.SetKey(key.ToPtr())
				pkg, err := external.NewPackage(p.Segment())
				throw(err)
				throw(pkg.SetManifest(dbPkg.Manifest))
				throw(pkg.SetAppId(dbPkg.AppID))
				_ = pkg.SetController(external.Package_Controller_ServerToClient(pkgController{
					visitorSessionImpl: s.visitor,
					pkg:                dbPkg,
				}))
				// TODO: controller
				_ = p.SetValue(pkg.ToPtr())
				return nil
			}))
		}
		fut, rel := into.Ready(ctx, nil)
		defer rel()
		throw(into.WaitStreaming())
		_, err = fut.Struct()
		throw(err)
	})
}

func (s userSessionImpl) UninstallPackage(ctx context.Context, p external.UserSession_uninstallPackage) error {
	return exn.Try0(func(throw exn.Thrower) {
		id, err := p.Args().Id()
		throw(err)
		results, err := p.AllocResults()
		throw(err)
		refuse := func(reason string) {
			results.SetOk(false)
			throw(results.SetReason(reason))
		}

		tx, err := s.visitor.server.db.BeginWriteTx(ctx)
		exn.WrapThrow(throw, "starting transaction", err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(s.visitor.userSession.Credential)
		exn.WrapThrow(throw, "getting account id", err)
		role, err := tx.CredentialRole(s.visitor.userSession.Credential)
		exn.WrapThrow(throw, "getting role", err)

		if !role.Encompasses(types.RoleUser) {
			refuse(ErrInsufficientRole.Error())
			return
		}

		pkg, reason, err := s.visitor.server.uninstallPackage(
			tx,
			role,
			accountID,
			types.ID[database.Package](id),
		)
		exn.WrapThrow(throw, "uninstalling package", err)
		if reason != "" {
			refuse(reason)
			return
		}
		exn.WrapThrow(throw, "committing transaction", tx.Commit())

		s.visitor.server.removePackageDir(pkg.ID)

		results.SetOk(true)
		throw(results.SetReason(""))
	})
}

// findAccountsLimit bounds UserSession.findAccounts results: the share dialog
// has an autocomplete, not a directory.
const findAccountsLimit = 10

// lookupAccounts is the shared implementation behind UserSession.findAccounts
// and the shell bridge's account lookup: it runs FindAccounts with the caller's
// role and applies the M2-04 R6 email privacy rule (email only for admins, or
// when it is the exact address searched for; a prefix search cannot harvest
// addresses). Empty results are a non-nil slice so JSON encodes [].
func lookupAccounts(
	tx database.Tx,
	role types.Role,
	query string,
) ([]shellAccountLookupDTO, error) {
	accounts, err := tx.FindAccounts(query, findAccountsLimit, role.Encompasses(types.RoleUser))
	if err != nil {
		return nil, err
	}
	out := make([]shellAccountLookupDTO, 0, len(accounts))
	isAdmin := role.Encompasses(types.RoleAdmin)
	for _, a := range accounts {
		email := ""
		if isAdmin || (a.Email != "" && strings.EqualFold(a.Email, strings.TrimSpace(query))) {
			email = a.Email
		}
		out = append(out, shellAccountLookupDTO{
			ID:          string(a.ID),
			DisplayName: a.DisplayName,
			Handle:      a.Handle,
			Email:       email,
		})
	}
	return out, nil
}

func (s userSessionImpl) FindAccounts(ctx context.Context, p external.UserSession_findAccounts) error {
	return exn.Try0(func(throw exn.Thrower) {
		query, err := p.Args().Query()
		throw(err)
		results, err := p.AllocResults()
		throw(err)
		tx, err := s.visitor.server.db.BeginTx(ctx)
		throw(err)
		defer tx.Rollback()
		role, err := tx.CredentialRole(s.visitor.userSession.Credential)
		throw(err)
		// A visitor session is never handed a UserSession capability, so
		// prefix matching is always allowed here; the check keeps the
		// privacy rule visible if that ever changes.
		accounts, err := lookupAccounts(tx, role, query)
		throw(err)
		dst, err := results.NewAccounts(int32(len(accounts)))
		throw(err)
		for i, a := range accounts {
			item := dst.At(i)
			throw(item.SetId(a.ID))
			throw(item.SetDisplayName(a.DisplayName))
			throw(item.SetHandle(a.Handle))
			throw(item.SetEmail(a.Email))
		}
		throw(tx.Commit())
	})
}

// sharingLinkGroup is one owned grain with live sharing links, as returned by
// listSharingLinkGroups.
type sharingLinkGroup struct {
	Grain  database.GrainInfo
	Tokens []database.SharingTokenInfo
}

// listSharingLinkGroups returns the caller's owned grains that have live
// sharing tokens, sorted by grain title then id, tokens newest first. It is
// shared by UserSession.listSharingTokens and the shell bridge's
// /shell/api/sharing-links endpoint: a grain the caller merely holds a grant
// on is skipped rather than surfacing a per-row error (only the owner manages
// its links).
func listSharingLinkGroups(
	tx database.Tx,
	accountID types.AccountID,
) ([]sharingLinkGroup, error) {
	views, err := tx.AccountKeyring(accountID).AllUiViews()
	if err != nil {
		return nil, err
	}
	var groups []sharingLinkGroup
	for _, view := range views {
		if view.Grain.Owner != string(accountID) {
			continue
		}
		tokens, err := tx.SharingTokensForGrain(view.Grain.ID)
		if err != nil {
			return nil, err
		}
		if len(tokens) == 0 {
			continue
		}
		groups = append(groups, sharingLinkGroup{Grain: view.Grain, Tokens: tokens})
	}
	// AllUiViews has no ORDER BY, so sort for a stable page between loads.
	// Within a group SharingTokensForGrain already sorts newest first.
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].Grain.Title != groups[j].Grain.Title {
			return groups[i].Grain.Title < groups[j].Grain.Title
		}
		return groups[i].Grain.ID < groups[j].Grain.ID
	})
	return groups, nil
}

func (s userSessionImpl) ListSharingTokens(ctx context.Context, p external.UserSession_listSharingTokens) error {
	return exn.Try0(func(throw exn.Thrower) {
		results, err := p.AllocResults()
		throw(err)
		tx, err := s.visitor.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(s.visitor.userSession.Credential)
		exn.WrapThrow(throw, "getting account id", err)
		groups, err := listSharingLinkGroups(tx, accountID)
		throw(err)

		dst, err := results.NewGrains(int32(len(groups)))
		throw(err)
		for i, group := range groups {
			item := dst.At(i)
			throw(item.SetGrainId(string(group.Grain.ID)))
			throw(item.SetGrainTitle(group.Grain.Title))
			tokens, err := item.NewTokens(int32(len(group.Tokens)))
			throw(err)
			for j, token := range group.Tokens {
				if err := setSharingTokenInfo(tokens.At(j), token); err != nil {
					throw(err)
				}
			}
		}
		throw(tx.Commit())
	})
}

// activityPageLimit caps one activity() reply. The shell asks for everything
// newer than its cursor; a burst larger than this is truncated to the newest
// events, and the badge (unreadCount) stays exact.
const activityPageLimit = 200

// listActivityPage loads one activity page and advances the cursor to the
// highest event id returned, or leaves it at since for an empty page. Shared
// by UserSession.activity and the shell bridge so the cursor contract cannot
// drift between the two transports.
func listActivityPage(tx database.Tx, accountID types.AccountID, since int64) ([]database.ActivityEntry, uint64, error) {
	entries, err := tx.ActivityForAccount(accountID, since, activityPageLimit)
	if err != nil {
		return nil, 0, err
	}
	next := since
	for _, e := range entries {
		if e.ID > next {
			next = e.ID
		}
	}
	return entries, uint64(next), nil
}

// Activity lists the caller's feed (M4-06a). See the schema comment for the
// cursor contract: `since` 0 loads the newest page, and `next` is the id of the
// newest event returned.
func (s userSessionImpl) Activity(ctx context.Context, p external.UserSession_activity) error {
	return exn.Try0(func(throw exn.Thrower) {
		since := int64(p.Args().Since())
		results, err := p.AllocResults()
		throw(err)
		tx, err := s.visitor.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(s.visitor.userSession.Credential)
		exn.WrapThrow(throw, "getting account id", err)
		entries, next, err := listActivityPage(tx, accountID, since)
		throw(err)
		events, err := results.NewEvents(int32(len(entries)))
		throw(err)
		for i, e := range entries {
			item := events.At(i)
			item.SetId(uint64(e.ID))
			throw(item.SetGrainId(string(e.GrainID)))
			throw(item.SetGrainTitle(e.GrainTitle))
			throw(item.SetPath(e.Path))
			throw(item.SetThreadPath(e.ThreadPath))
			item.SetTypeId(e.TypeID)
			throw(item.SetTitle(e.Title))
			throw(item.SetBody(e.Body))
			item.SetCreated(uint64(e.CreatedAt.Unix()))
			item.SetRead(!e.ReadAt.IsZero())
		}
		results.SetNext(next)
		throw(tx.Commit())
	})
}

func (s userSessionImpl) UnreadCount(ctx context.Context, p external.UserSession_unreadCount) error {
	return exn.Try0(func(throw exn.Thrower) {
		results, err := p.AllocResults()
		throw(err)
		tx, err := s.visitor.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(s.visitor.userSession.Credential)
		exn.WrapThrow(throw, "getting account id", err)
		count, err := tx.UnreadActivityCount(accountID)
		throw(err)
		results.SetCount(uint32(count))
		throw(tx.Commit())
	})
}

func (s userSessionImpl) MarkActivityRead(ctx context.Context, p external.UserSession_markActivityRead) error {
	return exn.Try0(func(throw exn.Thrower) {
		ids, err := p.Args().Ids()
		throw(err)
		rowIDs := make([]int64, 0, ids.Len())
		for i := 0; i < ids.Len(); i++ {
			rowIDs = append(rowIDs, int64(ids.At(i)))
		}
		results, err := p.AllocResults()
		throw(err)
		tx, err := s.visitor.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(s.visitor.userSession.Credential)
		exn.WrapThrow(throw, "getting account id", err)
		if _, err := tx.MarkActivityRead(accountID, rowIDs, time.Now()); err != nil {
			throw(err)
		}
		count, err := tx.UnreadActivityCount(accountID)
		throw(err)
		results.SetUnread(uint32(count))
		throw(tx.Commit())
	})
}

// OngoingNotifications lists the caller's live ongoing notifications (M4-06b).
// The rows are all the shell needs: scheduling, expiry and cancellation live on
// the server, and the app capability is never handed out.
func (s userSessionImpl) OngoingNotifications(ctx context.Context, p external.UserSession_ongoingNotifications) error {
	return exn.Try0(func(throw exn.Thrower) {
		results, err := p.AllocResults()
		throw(err)
		tx, err := s.visitor.server.db.BeginWriteTx(ctx)
		throw(err)
		defer tx.Rollback()
		accountID, err := tx.CredentialAccount(s.visitor.userSession.Credential)
		exn.WrapThrow(throw, "getting account id", err)
		rows, err := tx.OngoingNotificationsForAccount(accountID)
		throw(err)
		list, err := results.NewNotifications(int32(len(rows)))
		throw(err)
		for i, n := range rows {
			item := list.At(i)
			throw(item.SetId(n.ID))
			throw(item.SetGrainId(string(n.GrainID)))
			throw(item.SetGrainTitle(n.GrainTitle))
			throw(item.SetCaption(n.Caption))
			if !n.CreatedAt.IsZero() {
				item.SetCreated(uint64(n.CreatedAt.Unix()))
			}
		}
		throw(tx.Commit())
	})
}

// dismissOngoingNotification removes one notification owned by cred's account
// and releases the grain's stay-awake handle (M4-06b R4/R5). The row is
// deleted with the caller's account in the predicate, so another account's id
// is a silent no-op; a dismissed or already-ended id is too, because the shell
// may click a notification the app cancelled between polls. Shared by
// ExternalApi.dismissNotification and the shell bridge.
func dismissOngoingNotification(ctx context.Context, srv *server, cred types.Credential, id string) error {
	tx, err := srv.db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	accountID, err := tx.CredentialAccount(cred)
	if err != nil {
		return exc.WrapError("getting account id", err)
	}
	owned, err := tx.DeleteOngoingNotification(accountID, id)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if owned {
		// cancel tells the app first (grain.capnp: prepare for shutdown) and
		// then drops the keepalive; its own row deletion is a no-op now.
		srv.stayAwakes.cancel(id)
	}
	return nil
}

// DismissNotification removes one ongoing notification and releases the
// grain's stay-awake handle (M4-06b R4/R5). It delegates to the shared
// dismissOngoingNotification helper.
func (api externalApiImpl) DismissNotification(ctx context.Context, p external.ExternalApi_dismissNotification) error {
	if api.userSession.Credential.Type == "" {
		return ErrNotLoggedIn
	}
	return exn.Try0(func(throw exn.Thrower) {
		id, err := p.Args().Id()
		throw(err)
		if err := dismissOngoingNotification(ctx, api.server, api.userSession.Credential, id); err != nil {
			throw(err)
		}
	})
}

// setSharingTokenInfo copies one listed token into a capnp result struct. It
// is shared by the per-grain and cross-grain listings so both report the same
// fields. A zero creation time stays 0 (the shell renders "unknown").
func setSharingTokenInfo(dst external.SharingTokenInfo, token database.SharingTokenInfo) error {
	if err := dst.SetId(token.ID); err != nil {
		return err
	}
	if err := dst.SetNote(token.Note); err != nil {
		return err
	}
	perms, err := dst.NewPermissions(int32(len(token.Permissions)))
	if err != nil {
		return err
	}
	for i, granted := range token.Permissions {
		perms.Set(i, granted)
	}
	if !token.CreatedAt.IsZero() {
		dst.SetCreated(uint64(token.CreatedAt.Unix()))
	}
	return nil
}

type pkgController struct {
	visitorSessionImpl
	pkg database.Package
}

func newGrainID() types.GrainID {
	// Oversize buffer so we don't have to think too hard about decoded vs. encoded
	// length:
	var buf [64]byte
	_, err := rand.Read(buf[:])
	util.Chkfatal(err)
	return types.GrainID(base64.URLEncoding.EncodeToString(buf[:])[:22])
}

func (pc pkgController) Create(ctx context.Context, p external.Package_Controller_create) error {
	return exn.Try0(func(th exn.Thrower) {
		args := p.Args()
		actionIndex := args.ActionIndex()
		title, err := args.Title()
		exn.WrapThrow(th, "getting title", err)

		results, err := p.AllocResults()
		th(err)
		v, err := results.NewView()
		th(err)

		dto, err := pc.server.createGrainFromPackage(
			ctx, pc.userSession, pc.pkg, actionIndex, title, v,
		)
		th(err)
		_ = results.SetId(dto.ID)
	})
}

type userSessionImpl struct {
	visitor visitorSessionImpl
}

func (s userSessionImpl) InstallPackage(ctx context.Context, p external.UserSession_installPackage) error {
	global := p.Args().Global()
	if global {
		// Reject before creating the stream: an unauthorized global install
		// must fail at the call, not asynchronously through getPackage.
		tx, err := s.visitor.server.db.BeginTx(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		role, err := tx.CredentialRole(s.visitor.userSession.Credential)
		if err != nil {
			return err
		}
		if !role.Encompasses(types.RoleAdmin) {
			return ErrInsufficientRole
		}
	}
	results, err := p.AllocResults()
	if err != nil {
		return err
	}
	_ = results.SetStream(external.Package_InstallStream_ServerToClient(
		newInstallStream(s, global),
	))
	return nil
}
