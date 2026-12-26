package servermain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"capnproto.org/go/capnp/v3"
	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/capnp/external"
	spk "zenhack.net/go/tempest/capnp/package"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	websession "zenhack.net/go/tempest/capnp/web-session"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
)

// Powerbox provider session shell bridge endpoints (M17-12).

type shellPowerboxProviderSessionRequest struct {
	RequestingGrainID string   `json:"requestingGrainId"`
	ProviderID        string   `json:"providerId"`
	Kind              string   `json:"kind"`
	QueryIndex        uint32   `json:"queryIndex"`
	TabID             string   `json:"tabId"`
	OfferToken        string   `json:"offerToken"`
	Query             []string `json:"query"`
}

type shellPowerboxProviderSessionResponse struct {
	SessionID  string `json:"sessionId,omitempty"`
	SessionURL string `json:"sessionUrl,omitempty"`
	Token      string `json:"token,omitempty"`
	Done       bool   `json:"done,omitempty"`
}

// powerboxGrainSessionURL builds the ui-* iframe URL for a provider grain. It
// mirrors the shell's grain iframe URL (/_sandstorm-init with sandstorm-sid
// and sandstorm-tab) plus the sandstorm-powerbox=1 marker; the sealed cookie
// is the security boundary.
func (s *server) powerboxGrainSessionURL(
	req *http.Request,
	grainID types.GrainID,
	sealed, tabID string,
) string {
	scheme := "http"
	if s.cfg.HTTP.isHTTPS(req) {
		scheme = "https"
	}
	q := url.Values{}
	q.Set("sandstorm-sid", sealed)
	q.Set("sandstorm-tab", tabID)
	q.Set("sandstorm-powerbox", "1")
	q.Set("path", "/")
	return fmt.Sprintf("%s://ui-%s.%s/_sandstorm-init?%s",
		scheme, grainID, s.cfg.HTTP.RootDomain, q.Encode())
}

// sealPowerboxGrainSession mints a provider grain session cookie carrying the
// purpose that selects newRequestSession/newOfferSession.
func (s *server) sealPowerboxGrainSession(
	sess session.UserSession,
	accountID types.AccountID,
	providerGrain types.GrainID,
	purpose session.PowerboxSession,
) (string, error) {
	return session.GrainSession{
		GrainID:   providerGrain,
		SessionID: sess.SessionID,
		AccountID: string(accountID),
		TabID:     purpose.TabID,
		Powerbox:  &purpose,
	}.Seal(s.sessionStore)
}

// startProviderGrain starts a provider grain's container lazily (after the
// user selected it) and releases the view; nothing is executed before the
// selection reaches this point.
func (s *server) startProviderGrain(ctx context.Context, grainID types.GrainID) error {
	endStandby := s.beginGrainActivity(grainID)
	defer endStandby()
	view, err := s.currentGrainView(ctx, grainID)
	if err != nil {
		return err
	}
	view.Release()
	return nil
}

// providerSessionForGrain creates the providerSession entry and returns the
// response carrying the opaque id and iframe URL.
func (s *server) providerSessionForGrain(
	req *http.Request,
	sess session.UserSession,
	accountID types.AccountID,
	ps providerSession,
) (shellPowerboxProviderSessionResponse, error) {
	if ps.bindings.accountID == "" {
		ps.bindings = powerboxBindings{
			accountID: accountID,
			grainID:   ps.providerGrain,
			sessionID: session.IDKey(sess.SessionID),
		}
	}
	id, err := s.powerbox.addProviderSession(ps)
	if err != nil {
		return shellPowerboxProviderSessionResponse{}, err
	}
	sealed, err := s.sealPowerboxGrainSession(sess, accountID, ps.providerGrain, session.PowerboxSession{
		Kind:              ps.kind,
		RequestingGrainID: string(ps.requestingGrain),
		QueryIndex:        ps.queryIndex,
		OfferToken:        ps.offerToken,
		TabID:             ps.tabID,
		SessionID:         id,
	})
	if err != nil {
		s.powerbox.closeProviderSession(id, accountID, session.IDKey(sess.SessionID))
		return shellPowerboxProviderSessionResponse{}, err
	}
	return shellPowerboxProviderSessionResponse{
		SessionID:  id,
		SessionURL: s.powerboxGrainSessionURL(req, ps.providerGrain, sealed, ps.tabID),
	}, nil
}

// handleShellPowerboxProviderSession implements
// POST /shell/api/powerbox/providers/session. It validates the caller's access
// to the requesting grain and provider source, and either opens an embedded
// provider UI session (provider-grain / offer providers and create-new
// capability offers) or runs the create-new / manifest-API flow synchronously
// and returns a single-use request token.
func (s *server) handleShellPowerboxProviderSession(w http.ResponseWriter, req *http.Request) {
	sess, accountID := shellSession(req)

	var payload shellPowerboxProviderSessionRequest
	dec := json.NewDecoder(req.Body)
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if payload.RequestingGrainID == "" {
		s.writeJSONError(w, http.StatusBadRequest, "no requesting grain was named")
		return
	}
	if payload.TabID == "" {
		payload.TabID = tokenutil.Gen128Base64()
	}
	requestingGrain := types.GrainID(payload.RequestingGrainID)

	tx, err := s.db.BeginTx(req.Context())
	if err != nil {
		s.log.Error("shell powerbox provider: beginning transaction", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start powerbox provider")
		return
	}
	_, _, permErr := lookupPermissions(tx, accountID, requestingGrain)
	role, roleErr := tx.CredentialRole(sess.Credential)
	tx.Rollback()
	if permErr != nil {
		s.writeJSONError(w, http.StatusForbidden, errPowerboxRequestingGrainAccess.Error())
		return
	}
	if roleErr != nil {
		s.writeJSONError(w, http.StatusForbidden, "no access to requesting grain")
		return
	}

	decoded, err := powerbox.DecodeQuery(payload.Query)
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, errShellPowerboxBadQuery.Error())
		return
	}
	queryDescs, err := powerboxQueryDescriptors(decoded)
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, errShellPowerboxBadQuery.Error())
		return
	}

	switch payload.Kind {
	case "request":
		s.startPowerboxRequestProvider(w, req, sess, accountID, role, requestingGrain, payload, queryDescs)
	case "offer":
		s.startPowerboxOfferProvider(w, req, sess, accountID, requestingGrain, payload)
	default:
		s.writeJSONError(w, http.StatusBadRequest, "unknown powerbox provider kind")
	}
}

// parsePkgProviderID splits "pkg:<pkgId>:<actionIndex>".
func parsePkgProviderID(providerID string) (types.ID[database.Package], uint32, bool) {
	rest := strings.TrimPrefix(providerID, "pkg:")
	i := strings.LastIndex(rest, ":")
	if i <= 0 || i == len(rest)-1 {
		return "", 0, false
	}
	n, err := strconv.ParseUint(rest[i+1:], 10, 32)
	if err != nil {
		return "", 0, false
	}
	return types.ID[database.Package](rest[:i]), uint32(n), true
}

// parseAPIProviderID splits "api:<pkgId>:<name>".
func parseAPIProviderID(providerID string) (types.ID[database.Package], string, bool) {
	rest := strings.TrimPrefix(providerID, "api:")
	i := strings.Index(rest, ":")
	if i <= 0 || i == len(rest)-1 {
		return "", "", false
	}
	return types.ID[database.Package](rest[:i]), rest[i+1:], true
}

// loadPowerboxPackage reads a package and checks the account may use it.
func (s *server) loadPowerboxPackage(
	ctx context.Context,
	accountID types.AccountID,
	role types.Role,
	pkgID types.ID[database.Package],
) (database.Package, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return database.Package{}, err
	}
	defer tx.Rollback()
	pkg, ready, err := tx.PackageByID(pkgID)
	if err != nil {
		return database.Package{}, err
	}
	if !ready || !packageAccessibleTo(role, accountID, pkg) {
		return database.Package{}, errors.New("no access to this package")
	}
	return pkg, nil
}

// requestTokenForCapability registers an already-built capability as a
// single-use request entry bound to the requesting grain and returns its token.
func (s *server) requestTokenForCapability(
	sess session.UserSession,
	accountID types.AccountID,
	requestingGrain types.GrainID,
	query []pb.PowerboxDescriptor,
	client capnp.Client,
) (string, error) {
	token, err := s.powerbox.addRequest(powerboxBindings{
		accountID: accountID,
		grainID:   requestingGrain,
		sessionID: session.IDKey(sess.SessionID),
	}, query, client)
	if err != nil {
		client.Release()
		return "", err
	}
	return token, nil
}

// startPowerboxRequestProvider handles the request-provider kinds.
func (s *server) startPowerboxRequestProvider(
	w http.ResponseWriter,
	req *http.Request,
	sess session.UserSession,
	accountID types.AccountID,
	role types.Role,
	requestingGrain types.GrainID,
	payload shellPowerboxProviderSessionRequest,
	queryDescs []pb.PowerboxDescriptor,
) {
	ctx := req.Context()
	switch {
	case strings.HasPrefix(payload.ProviderID, "grain:"):
		providerGrain := types.GrainID(strings.TrimPrefix(payload.ProviderID, "grain:"))
		if providerGrain == "" {
			s.writeJSONError(w, http.StatusBadRequest, errPowerboxNoPickedGrain.Error())
			return
		}
		if err := s.checkGrainAccess(ctx, accountID, providerGrain); err != nil {
			s.writeJSONError(w, http.StatusForbidden, errPowerboxPickedGrainAccess.Error())
			return
		}
		if _, err := s.matchedRequestDescriptors(providerGrain, queryDescs); err != nil {
			s.writeJSONError(w, http.StatusBadRequest, "the provider no longer matches this request")
			return
		}
		if err := s.startProviderGrain(ctx, providerGrain); err != nil {
			s.log.Error("shell powerbox provider: starting provider grain", "grain", providerGrain, "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not start powerbox provider")
			return
		}
		resp, err := s.providerSessionForGrain(req, sess, accountID, providerSession{
			kind:            "request",
			providerID:      payload.ProviderID,
			requestingGrain: requestingGrain,
			providerGrain:   providerGrain,
			queryIndex:      payload.QueryIndex,
			query:           queryDescs,
			tabID:           payload.TabID,
		})
		if err != nil {
			s.log.Error("shell powerbox provider: opening provider session", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not start powerbox provider")
			return
		}
		s.writeJSON(w, http.StatusOK, resp)

	case strings.HasPrefix(payload.ProviderID, "pkg:"):
		if len(queryDescs) == 0 {
			s.writeJSONError(w, http.StatusBadRequest, errShellPowerboxBadQuery.Error())
			return
		}
		pkgID, actionIndex, ok := parsePkgProviderID(payload.ProviderID)
		if !ok {
			s.writeJSONError(w, http.StatusBadRequest, "unknown provider")
			return
		}
		pkg, err := s.loadPowerboxPackage(ctx, accountID, role, pkgID)
		if err != nil {
			s.writeJSONError(w, http.StatusForbidden, "no access to this package")
			return
		}
		actions, err := pkg.Manifest.Actions()
		if err != nil || actionIndex >= uint32(actions.Len()) {
			s.writeJSONError(w, http.StatusBadRequest, errInvalidActionIndex.Error())
			return
		}
		if input := actions.At(int(actionIndex)).Input(); !input.IsValid() ||
			input.Which() != spk.Manifest_Action_input_Which_none {
			s.writeJSONError(w, http.StatusBadRequest, "this action cannot create a grain from a request")
			return
		}
		appTitle := manifestAppTitle(pkg.Manifest)
		if appTitle == "" {
			appTitle = string(pkg.ID)
		}
		dto, err := s.createGrainFromPackage(ctx, sess, pkg, actionIndex, appTitle, external.UiView{})
		if err != nil {
			s.log.Error("shell powerbox provider: creating grain", "package", string(pkg.ID), "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create the new grain")
			return
		}
		newGrain := types.GrainID(dto.ID)
		ws, err := s.getWebSession(ctx, webSessionParams{}, session.GrainSession{
			GrainID:   newGrain,
			SessionID: sess.SessionID,
			AccountID: string(accountID),
			TabID:     payload.TabID,
		})
		if err != nil {
			s.log.Error("shell powerbox provider: opening new grain session", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create the new grain")
			return
		}
		token, err := s.requestTokenForCapability(sess, accountID, requestingGrain, queryDescs, capnp.Client(ws))
		if err != nil {
			s.log.Error("shell powerbox provider: registering new grain capability", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create the new grain")
			return
		}
		s.writeJSON(w, http.StatusOK, shellPowerboxProviderSessionResponse{Token: token, Done: true})

	case strings.HasPrefix(payload.ProviderID, "api:"):
		s.startManifestAPIRequestProvider(w, req, sess, accountID, role, requestingGrain, payload, queryDescs)

	default:
		s.writeJSONError(w, http.StatusBadRequest, "unknown provider")
	}
}

// startManifestAPIRequestProvider handles a manifest PowerboxApi request: it
// wraps the provider grain's WebSession in an in-process ApiSession and
// registers it as a request token for the requesting grain.
func (s *server) startManifestAPIRequestProvider(
	w http.ResponseWriter,
	req *http.Request,
	sess session.UserSession,
	accountID types.AccountID,
	role types.Role,
	requestingGrain types.GrainID,
	payload shellPowerboxProviderSessionRequest,
	queryDescs []pb.PowerboxDescriptor,
) {
	ctx := req.Context()
	pkgID, apiName, ok := parseAPIProviderID(payload.ProviderID)
	if !ok {
		s.writeJSONError(w, http.StatusBadRequest, "unknown provider")
		return
	}
	if len(queryDescs) == 0 {
		s.writeJSONError(w, http.StatusBadRequest, errShellPowerboxBadQuery.Error())
		return
	}
	pkg, err := s.loadPowerboxPackage(ctx, accountID, role, pkgID)
	if err != nil {
		s.writeJSONError(w, http.StatusForbidden, "no access to this package")
		return
	}
	cfg := s.readBridgeConfigOnDemand(pkg.ID)
	var (
		manifestPerms []bool
		found         bool
	)
	if cfg.IsValid() {
		if apis, err := cfg.PowerboxApis(); err == nil {
			for i := 0; i < apis.Len(); i++ {
				name, nameErr := apis.At(i).Name()
				if nameErr != nil || name != apiName {
					continue
				}
				found = true
				if perms, permsErr := apis.At(i).Permissions(); permsErr == nil && perms.IsValid() {
					manifestPerms = make([]bool, perms.Len())
					for j := range manifestPerms {
						manifestPerms[j] = perms.At(j)
					}
				}
				break
			}
		}
	}
	if !found {
		s.writeJSONError(w, http.StatusNotFound, "no such API in this app")
		return
	}

	providerGrain, err := s.findOrCreateAPIGrain(ctx, sess, accountID, pkg)
	if err != nil {
		s.log.Error("shell powerbox provider: preparing API grain", "package", string(pkg.ID), "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start the API provider")
		return
	}
	ws, err := s.getWebSession(ctx, webSessionParams{}, session.GrainSession{
		GrainID:   providerGrain,
		SessionID: sess.SessionID,
		AccountID: string(accountID),
		TabID:     payload.TabID,
	})
	if err != nil {
		s.log.Error("shell powerbox provider: opening API grain session", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start the API provider")
		return
	}
	permNames, err := s.grainPermissionNames(providerGrain)
	if err != nil {
		ws.Release()
		s.log.Error("shell powerbox provider: reading permission names", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start the API provider")
		return
	}
	impl := &apiSessionImpl{
		server:         s,
		ws:             ws,
		accountID:      accountID,
		grainID:        providerGrain,
		apiName:        apiName,
		manifestPerms:  manifestPerms,
		permissionName: permNames,
	}
	client := capnp.Client(websession.WebSession_ServerToClient(impl))
	token, err := s.requestTokenForCapability(sess, accountID, requestingGrain, queryDescs, client)
	if err != nil {
		s.log.Error("shell powerbox provider: registering API capability", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not start the API provider")
		return
	}
	s.writeJSON(w, http.StatusOK, shellPowerboxProviderSessionResponse{Token: token, Done: true})
}

// findOrCreateAPIGrain returns a grain of the package the account can use (an
// existing keyring grain, else a new one created from action 0). It only runs
// after the user selected the manifest API choice.
func (s *server) findOrCreateAPIGrain(
	ctx context.Context,
	sess session.UserSession,
	accountID types.AccountID,
	pkg database.Package,
) (types.GrainID, error) {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return "", err
	}
	views, vErr := tx.AccountKeyring(accountID).AllUiViews()
	if vErr == nil {
		for _, view := range views {
			pkgID, pErr := tx.GrainPackageID(view.Grain.ID)
			if pErr != nil || pkgID != string(pkg.ID) {
				continue
			}
			trashed, tErr := tx.GrainTrashed(view.Grain.ID)
			if tErr == nil && !trashed {
				tx.Rollback()
				return view.Grain.ID, nil
			}
		}
	}
	tx.Rollback()
	actions, err := pkg.Manifest.Actions()
	if err != nil || actions.Len() == 0 {
		return "", errors.New("package has no action to start a grain")
	}
	title := manifestAppTitle(pkg.Manifest)
	if title == "" {
		title = string(pkg.ID)
	}
	dto, err := s.createGrainFromPackage(ctx, sess, pkg, 0, title, external.UiView{})
	if err != nil {
		return "", err
	}
	return types.GrainID(dto.ID), nil
}

// grainPermissionNames returns the app's current permission names from the
// grain's cached ViewInfo.
func (s *server) grainPermissionNames(grainID types.GrainID) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	viewInfo, ok, err := tx.GrainViewInfo(grainID)
	if err != nil || !ok || !viewInfo.IsValid() {
		return nil, err
	}
	perms, err := viewInfo.Permissions()
	if err != nil {
		return nil, err
	}
	names := make([]string, perms.Len())
	for i := 0; i < perms.Len(); i++ {
		if name, err := perms.At(i).Name(); err == nil {
			names[i] = name
		}
	}
	return names, nil
}

func (s *server) checkGrainAccess(ctx context.Context, accountID types.AccountID, grainID types.GrainID) error {
	tx, err := s.db.BeginTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, _, err = lookupPermissions(tx, accountID, grainID)
	return err
}

// startPowerboxOfferProvider handles offer-kind providers: a grain that
// advertises matchOffers, or a create-new action with a capability input.
func (s *server) startPowerboxOfferProvider(
	w http.ResponseWriter,
	req *http.Request,
	sess session.UserSession,
	accountID types.AccountID,
	requestingGrain types.GrainID,
	payload shellPowerboxProviderSessionRequest,
) {
	ctx := req.Context()
	if payload.OfferToken == "" {
		s.writeJSONError(w, http.StatusBadRequest, "no offer token was given")
		return
	}
	offerDesc, ok := s.powerbox.offerDescriptorForShell(
		payload.OfferToken, accountID, session.IDKey(sess.SessionID),
	)
	if !ok {
		s.writeJSONError(w, http.StatusNotFound, ErrPowerboxTokenInvalid.Error())
		return
	}
	switch {
	case strings.HasPrefix(payload.ProviderID, "grain:"):
		providerGrain := types.GrainID(strings.TrimPrefix(payload.ProviderID, "grain:"))
		if providerGrain == "" {
			s.writeJSONError(w, http.StatusBadRequest, errPowerboxNoPickedGrain.Error())
			return
		}
		if err := s.checkGrainAccess(ctx, accountID, providerGrain); err != nil {
			s.writeJSONError(w, http.StatusForbidden, errPowerboxPickedGrainAccess.Error())
			return
		}
		if err := s.startProviderGrain(ctx, providerGrain); err != nil {
			s.log.Error("shell powerbox provider: starting offer provider grain", "grain", providerGrain, "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not start powerbox provider")
			return
		}
		resp, err := s.providerSessionForGrain(req, sess, accountID, providerSession{
			kind:            "offer",
			providerID:      payload.ProviderID,
			requestingGrain: requestingGrain,
			providerGrain:   providerGrain,
			queryIndex:      payload.QueryIndex,
			query:           []pb.PowerboxDescriptor{offerDesc},
			offerToken:      payload.OfferToken,
			offerDescriptor: offerDesc,
			tabID:           payload.TabID,
		})
		if err != nil {
			s.log.Error("shell powerbox provider: opening offer provider session", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not start powerbox provider")
			return
		}
		s.writeJSON(w, http.StatusOK, resp)

	case strings.HasPrefix(payload.ProviderID, "pkg:"):
		pkgID, actionIndex, ok := parsePkgProviderID(payload.ProviderID)
		if !ok {
			s.writeJSONError(w, http.StatusBadRequest, "unknown provider")
			return
		}
		tx, err := s.db.BeginTx(ctx)
		if err != nil {
			s.writeJSONError(w, http.StatusInternalServerError, "could not start powerbox provider")
			return
		}
		role, _ := tx.CredentialRole(sess.Credential)
		tx.Rollback()
		pkg, err := s.loadPowerboxPackage(ctx, accountID, role, pkgID)
		if err != nil {
			s.writeJSONError(w, http.StatusForbidden, "no access to this package")
			return
		}
		actions, err := pkg.Manifest.Actions()
		if err != nil || actionIndex >= uint32(actions.Len()) {
			s.writeJSONError(w, http.StatusBadRequest, errInvalidActionIndex.Error())
			return
		}
		input := actions.At(int(actionIndex)).Input()
		if !input.IsValid() || input.Which() != spk.Manifest_Action_input_Which_capability {
			s.writeJSONError(w, http.StatusBadRequest, "this action does not accept a capability offer")
			return
		}
		descList, err := input.Capability()
		if err != nil {
			s.writeJSONError(w, http.StatusBadRequest, "unreadable action input")
			return
		}
		provisions := make([]pb.PowerboxDescriptor, 0, descList.Len())
		for i := 0; i < descList.Len(); i++ {
			if descList.At(i).IsValid() {
				provisions = append(provisions, descList.At(i))
			}
		}
		matched, quality := powerbox.MatchDescriptorLists([]pb.PowerboxDescriptor{offerDesc}, provisions)
		if !matched || quality == pb.PowerboxDescriptor_MatchQuality_unacceptable {
			s.writeJSONError(w, http.StatusBadRequest, "this action does not accept this offer")
			return
		}
		appTitle := manifestAppTitle(pkg.Manifest)
		if appTitle == "" {
			appTitle = string(pkg.ID)
		}
		dto, err := s.createGrainFromPackage(ctx, sess, pkg, actionIndex, appTitle, external.UiView{})
		if err != nil {
			s.log.Error("shell powerbox provider: creating grain for offer", "package", string(pkg.ID), "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not create the new grain")
			return
		}
		newGrain := types.GrainID(dto.ID)
		if err := s.startProviderGrain(ctx, newGrain); err != nil {
			s.log.Error("shell powerbox provider: starting new offer grain", "grain", newGrain, "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not start powerbox provider")
			return
		}
		resp, err := s.providerSessionForGrain(req, sess, accountID, providerSession{
			kind:            "offer",
			providerID:      payload.ProviderID,
			requestingGrain: requestingGrain,
			providerGrain:   newGrain,
			queryIndex:      payload.QueryIndex,
			query:           []pb.PowerboxDescriptor{offerDesc},
			offerToken:      payload.OfferToken,
			offerDescriptor: offerDesc,
			tabID:           payload.TabID,
		})
		if err != nil {
			s.log.Error("shell powerbox provider: opening new offer provider session", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not start powerbox provider")
			return
		}
		s.writeJSON(w, http.StatusOK, resp)

	default:
		s.writeJSONError(w, http.StatusBadRequest, "unknown provider")
	}
}

// handleShellPowerboxProviderClose implements
// POST /shell/api/powerbox/providers/{sessionId}/close. Unknown or foreign ids
// are ignored like dismissNotification; the owning session closes and every
// unclaimed request entry it minted is released.
func (s *server) handleShellPowerboxProviderClose(w http.ResponseWriter, req *http.Request) {
	sess, accountID := shellSession(req)
	id := mux.Vars(req)["sessionId"]
	if id != "" {
		s.powerbox.closeProviderSession(id, accountID, session.IDKey(sess.SessionID))
	}
	s.writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
