package servermain

import (
	"context"
	"errors"
	"sort"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/grain"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
)

// Powerbox provider sessions (M17-12).
//
// A provider grain's UI is embedded in the shell modal through an ordinary
// ui-* grain iframe session whose sealed GrainSession cookie carries a
// PowerboxSession purpose. The cookie selects the purpose only: every request
// revalidates the purpose against the server-side providerSession registry and
// the account's live grant.

// powerboxSessionCtxImpl is the SessionContext handed to a grain started with
// UiView.newRequestSession/newOfferSession. It embeds sessionCtxImpl (so the
// ordinary session methods keep their behaviour) and implements
// fulfillRequest: the provider app hands back the capability that answers the
// original request.
type powerboxSessionCtxImpl struct {
	sessionCtxImpl

	sessionKind       string
	providerSessionID string
	requestingGrain   types.GrainID
	queryIndex        uint32
	query             []pb.PowerboxDescriptor
}

// FulfillRequest implements SessionContext.fulfillRequest for request provider
// sessions. It verifies the capability's descriptor matches the original
// request, that the requested permissions are within the provider's grant and
// its live grant, registers the capability as a single-use request entry bound
// to (account, requesting grain, user session) and pushes a powerboxFulfilled
// frame (with the bearer token) to the owning shell's SSE stream.
func (c powerboxSessionCtxImpl) FulfillRequest(ctx context.Context, p grain.SessionContext_fulfillRequest) error {
	if err := c.ensureLive("SessionContext.fulfillRequest"); err != nil {
		return err
	}
	if c.server == nil || c.providerSessionID == "" {
		return exc.New(exc.Failed, "SessionContext.fulfillRequest",
			"this session is not a powerbox request session")
	}
	args := p.Args()
	if !args.HasCap() || !args.Cap().IsValid() {
		return exc.New(exc.Failed, "SessionContext.fulfillRequest", "no capability to fulfill the request with")
	}
	descriptor, err := args.Descriptor()
	if err != nil {
		return exc.WrapError("SessionContext.fulfillRequest", err)
	}
	if !capnp.Struct(descriptor).IsValid() {
		return exc.New(exc.Failed, "SessionContext.fulfillRequest", "no descriptor for the fulfilled capability")
	}
	if c.sessionKind == "offer" {
		return c.fulfillOfferRequest(ctx, p, descriptor)
	}
	if c.sessionKind != "request" {
		return exc.New(exc.Failed, "SessionContext.fulfillRequest",
			"this session is not a powerbox request session")
	}
	matched := false
	for _, q := range c.query {
		if q.IsValid() && powerbox.DescriptorMatches(q, descriptor) {
			matched = true
			break
		}
	}
	if !matched {
		return exc.New(exc.Failed, "SessionContext.fulfillRequest",
			"the fulfilled capability does not match the original request")
	}

	requiredList, err := args.RequiredPermissions()
	if err != nil {
		return exc.WrapError("SessionContext.fulfillRequest", err)
	}
	required := make([]bool, requiredList.Len())
	for i := range required {
		required[i] = requiredList.At(i)
	}

	// Re-resolve the provider's live grant: a capability may not grant more
	// than the user currently holds on the provider grain, and not more than
	// this session was created with.
	tx, err := c.server.db.BeginTx(ctx)
	if err != nil {
		return exc.WrapError("SessionContext.fulfillRequest", err)
	}
	n := len(c.perms)
	if len(required) > n {
		n = len(required)
	}
	live, err := resolvePermissions(tx, c.accountID, c.grainID, n)
	tx.Rollback()
	if err != nil {
		return exc.New(exc.Failed, "SessionContext.fulfillRequest",
			"you no longer have access to this grain")
	}
	for i, needed := range required {
		if !needed {
			continue
		}
		if i >= len(live) || !live[i] || i >= len(c.perms) || !c.perms[i] {
			return exc.New(exc.Failed, "SessionContext.fulfillRequest",
				"you cannot grant a permission you do not hold on this grain")
		}
	}

	token, err := c.server.powerbox.addRequestKind(
		powerboxBindings{
			accountID: c.accountID,
			grainID:   c.requestingGrain,
			sessionID: c.sessionID,
		},
		c.query,
		args.Cap().AddRef(),
		powerbox.DescriptorIsUiView(descriptor),
	)
	if err != nil {
		return exc.WrapError("SessionContext.fulfillRequest", err)
	}
	c.server.powerbox.appendProviderMintedToken(c.providerSessionID, token)
	c.server.powerbox.emitBridge(
		c.accountID, c.sessionID, "powerboxFulfilled",
		map[string]any{
			"type":       "powerboxFulfilled",
			"sessionId":  c.providerSessionID,
			"token":      token,
			"queryIndex": c.queryIndex,
			"done":       false,
		},
	)
	return nil
}

// fulfillOfferRequest is fulfillRequest on an offer provider session: the
// provider hands back a capability to accept the offer, which resolves into
// the existing resolveShellOffer "add" path (save/attach to the user's
// keyring), consumes the original offer, and closes the provider session.
func (c powerboxSessionCtxImpl) fulfillOfferRequest(
	ctx context.Context,
	p grain.SessionContext_fulfillRequest,
	descriptor pb.PowerboxDescriptor,
) error {
	args := p.Args()
	requiredList, err := args.RequiredPermissions()
	if err != nil {
		return exc.WrapError("SessionContext.fulfillRequest", err)
	}
	required := make([]bool, requiredList.Len())
	for i := range required {
		required[i] = requiredList.At(i)
	}
	display, err := args.DisplayInfo()
	if err != nil {
		return exc.WrapError("SessionContext.fulfillRequest", err)
	}
	token, err := c.server.powerbox.addOffer(
		powerboxBindings{
			accountID: c.accountID,
			grainID:   c.grainID,
			sessionID: c.sessionID,
		},
		required,
		descriptor,
		display,
		args.Cap().AddRef(),
	)
	if err != nil {
		return exc.WrapError("SessionContext.fulfillRequest", err)
	}
	if _, err := resolveShellOffer(ctx, c.server, c.accountID, c.sessionID, token, "add", ""); err != nil {
		return exc.WrapError("SessionContext.fulfillRequest", err)
	}
	// The original offer is handled by this provider; consume it so the offer
	// modal closes, then close the provider session.
	if ps, ok := c.server.powerbox.lookupProviderSession(
		c.providerSessionID,
		powerboxBindings{accountID: c.accountID, grainID: c.grainID, sessionID: c.sessionID},
		c.requestingGrain,
	); ok && ps.offerToken != "" {
		if entry, err := c.server.powerbox.takeOfferForShell(ps.offerToken, c.accountID, c.sessionID); err == nil {
			entry.release()
		}
	}
	c.server.powerbox.closeProviderSession(c.providerSessionID, c.accountID, c.sessionID)
	return nil
}

// lookupPowerboxProvider validates a grain session's powerbox purpose against
// the provider session registry. The cookie supplies identity and purpose only;
// the registry lookup plus the live grant check bind it to the account, user
// session, provider grain and requesting grain.
func (s *server) lookupPowerboxProvider(
	sess session.GrainSession,
	accountID types.AccountID,
) (providerSession, bool) {
	purpose := sess.Powerbox
	if purpose == nil {
		return providerSession{}, false
	}
	if purpose.Kind != "request" && purpose.Kind != "offer" {
		return providerSession{}, false
	}
	if purpose.SessionID == "" || purpose.RequestingGrainID == "" {
		return providerSession{}, false
	}
	ps, ok := s.powerbox.lookupProviderSession(
		purpose.SessionID,
		powerboxBindings{
			accountID: accountID,
			grainID:   sess.GrainID,
			sessionID: session.IDKey(sess.SessionID),
		},
		types.GrainID(purpose.RequestingGrainID),
	)
	if !ok {
		return providerSession{}, false
	}
	if ps.kind != purpose.Kind || ps.tabID != purpose.TabID ||
		ps.queryIndex != purpose.QueryIndex || ps.offerToken != purpose.OfferToken ||
		ps.providerGrain != sess.GrainID {
		return providerSession{}, false
	}
	return ps, true
}

// matchedRequestDescriptors returns the query descriptors that the provider
// grain's cached matchRequests actually match, sorted best-match-first
// (quality order, then original query order). It is the requestInfo list
// passed to UiView.newRequestSession. If the provider no longer advertises a
// match, the list is empty and the session fails rather than starting an app
// with a capability it did not claim.
func (s *server) matchedRequestDescriptors(
	grainID types.GrainID,
	query []pb.PowerboxDescriptor,
) ([]pb.PowerboxDescriptor, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	viewInfo, ok, err := tx.GrainViewInfo(grainID)
	if err != nil {
		return nil, err
	}
	if !ok || !viewInfo.IsValid() {
		return nil, errors.New("provider no longer advertises this request")
	}
	raw, err := viewInfo.MatchRequests()
	if err != nil || !raw.IsValid() || raw.Len() == 0 {
		return nil, errors.New("provider no longer advertises this request")
	}
	provisions := make([]pb.PowerboxDescriptor, 0, raw.Len())
	for i := 0; i < raw.Len(); i++ {
		if raw.At(i).IsValid() {
			provisions = append(provisions, raw.At(i))
		}
	}

	type matched struct {
		desc    pb.PowerboxDescriptor
		quality int
		order   int
	}
	var matchedList []matched
	for i, q := range query {
		if !q.IsValid() {
			continue
		}
		ok, quality := powerbox.MatchDescriptorLists([]pb.PowerboxDescriptor{q}, provisions)
		if !ok || quality == pb.PowerboxDescriptor_MatchQuality_unacceptable {
			continue
		}
		matchedList = append(matchedList, matched{desc: q, quality: powerbox.QualityOrder(quality), order: i})
	}
	if len(matchedList) == 0 {
		return nil, errors.New("provider no longer advertises this request")
	}
	sort.SliceStable(matchedList, func(i, j int) bool {
		if matchedList[i].quality != matchedList[j].quality {
			return matchedList[i].quality < matchedList[j].quality
		}
		return matchedList[i].order < matchedList[j].order
	})
	out := make([]pb.PowerboxDescriptor, 0, len(matchedList))
	for _, m := range matchedList {
		out = append(out, m.desc)
	}
	return out, nil
}

// setDescriptorCopy copies src into dst's message and sets *out to it. Cap'n
// Proto pointers cannot cross messages, so a descriptor from the registry
// must be copied into the params message before SetDescriptor.
func copyDescriptorInto(dst func() (pb.PowerboxDescriptor, error), src pb.PowerboxDescriptor) error {
	target, err := dst()
	if err != nil {
		return err
	}
	return capnp.Struct(target).CopyFrom(capnp.Struct(src))
}
