package servermain

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"sort"
	"sync"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	cpserver "capnproto.org/go/capnp/v3/server"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/capnp/grain"
	"zenhack.net/go/tempest/capnp/ip"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	powerboxcommon "zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/container"
	"zenhack.net/go/tempest/internal/server/database"
	"zenhack.net/go/tempest/internal/server/session"
	"zenhack.net/go/tempest/internal/server/tokenutil"
	"zenhack.net/go/util/exn"
)

// powerboxTokenTTL is how long an offer or request token stays usable. Ten
// minutes is Sandstorm's choice: long enough for a user to finish the dialog,
// short enough that an abandoned entry does not keep a capability alive.
const powerboxTokenTTL = 10 * time.Minute

// powerboxSweepInterval is how often expired entries are released even if
// nobody looks at the registry. Lookups also sweep, so the interval only
// bounds how long an abandoned capability lives after expiry.
const powerboxSweepInterval = time.Minute

// ErrPowerboxTokenInvalid is returned for a token that is unknown, expired,
// already used, or bound to another account, grain or session. The cases are
// not distinguished on purpose: the token is the only key, so telling a
// caller which case applied would confirm a guess.
var ErrPowerboxTokenInvalid = errors.New("this powerbox request has expired or was already used")

// powerboxBindings is who a token belongs to. A token is only usable by the
// same account, the same grain, and the same user session that created it.
// Session ids are session.IDKey values; the grain's server-side connection
// carries the same user session id as the shell's, so a request token minted
// on the shell connection is claimable on the grain's connection.
type powerboxBindings struct {
	accountID types.AccountID
	grainID   types.GrainID
	sessionID string
}

func (b powerboxBindings) matches(other powerboxBindings) bool {
	return b.accountID == other.accountID &&
		b.grainID == other.grainID &&
		b.sessionID == other.sessionID
}

// offerEntry is a capability an app offered to the user through
// SessionContext.offer (M4-04b). The registry owns cap: adding an entry takes
// ownership of the caller's reference, and every removal path releases it.
type offerEntry struct {
	bindings powerboxBindings
	perms    []bool
	// descriptor and display are copies in a message the registry owns;
	// Cap'n Proto structs point into the message that delivered them.
	descriptor pb.PowerboxDescriptor
	display    pb.PowerboxDisplayInfo
	cap        capnp.Client
	created    time.Time
	expires    time.Time
}

func (e *offerEntry) release() {
	if e.cap.IsValid() {
		e.cap.Release()
	}
}

// requestEntry is a capability the user picked for a requesting grain
// (M4-04c), waiting to be exchanged with SessionContext.claimRequest.
type requestEntry struct {
	bindings powerboxBindings
	query    []pb.PowerboxDescriptor
	cap      capnp.Client
	expires  time.Time
	// isUiView is true when the picked capability is a Grain.UiView (the
	// normal picked-grain MainView). A non-zero claim mask attenuates a
	// UiView through a membrane that rewrites UserInfo.permissions; other
	// capabilities only get the tie gate (M17-13).
	isUiView bool
}

func (e *requestEntry) release() {
	if e.cap.IsValid() {
		e.cap.Release()
	}
}

// providerSession is one open embedded powerbox provider UI session (M17-12).
// It belongs to a user's shell session and a provider grain; the sealed
// GrainSession cookie carries only its opaque id and purpose, and every use
// revalidates the binding against this entry. It records the request query and
// every request token it minted so closing the modal, expiry and shutdown can
// release them all.
type providerSession struct {
	id       string
	bindings powerboxBindings

	// kind is "request" or "offer".
	kind string

	// providerID is the choice's provider id ("grain:<id>", "pkg:<pkg>:<n>",
	// "api:<pkg>:<name>"), kept so the server can revalidate the provider.
	providerID string

	// requestingGrain is the grain whose app asked/offered; providerGrain is
	// the grain whose UI session is running.
	requestingGrain types.GrainID
	providerGrain   types.GrainID

	queryIndex uint32
	// query holds the original request descriptors (copied). For offer
	// sessions it holds the offered descriptor.
	query []pb.PowerboxDescriptor

	offerToken      string
	offerDescriptor pb.PowerboxDescriptor

	tabID        string
	mintedTokens []string
	expires      time.Time
}

// powerboxRegistries holds the outstanding powerbox tokens for one server.
// Tokens live in memory only (R5): a restart invalidates them, which is fine
// at a ten-minute lifetime, and the database never sees a token until a later
// part persists a grant (as a hash).
type powerboxRegistries struct {
	mu        sync.Mutex
	now       func() time.Time
	offers    map[string]*offerEntry
	requests  map[string]*requestEntry
	providers map[string]*providerSession

	// subs are the live shell subscriptions, one per open _capnp-api
	// connection that called events(). They are keyed by an id the
	// connection owns, because a capability served by this process never
	// drops its last reference on its own: the connection removes its
	// subscriptions when it closes (connSubs.close).
	subs    map[uint64]*powerboxEventSub
	nextSub uint64

	// bridgeSubs are the shell bridge's SSE connections (GET /shell/api/events),
	// used for server-initiated frames other than offers (currently
	// "powerboxFulfilled"). Offers keep flowing through subs above.
	bridgeSubs    map[uint64]*bridgeEventSub
	nextBridgeSub uint64
}

// bridgeEvent is one typed frame pushed to a shell bridge SSE client.
type bridgeEvent struct {
	name string
	data []byte
}

type bridgeEventSub struct {
	accountID types.AccountID
	sessionID string
	ch        chan bridgeEvent
}

// powerboxEventSub is one shell connection's ServerEvents sink. The registry
// holds its own reference to the capability so a delivery can call it without
// racing the connection's teardown; connSubs.close releases it.
type powerboxEventSub struct {
	accountID types.AccountID
	sessionID string
	events    external.ServerEvents
}

func newPowerboxRegistries() *powerboxRegistries {
	return &powerboxRegistries{
		now:        time.Now,
		offers:     make(map[string]*offerEntry),
		requests:   make(map[string]*requestEntry),
		providers:  make(map[string]*providerSession),
		subs:       make(map[uint64]*powerboxEventSub),
		bridgeSubs: make(map[uint64]*bridgeEventSub),
	}
}

// newToken mints an unused 128-bit token. A collision is vanishingly unlikely,
// but minting again is cheaper than reasoning about what overwriting an entry
// would release. The caller holds r.mu.
func (r *powerboxRegistries) newToken() string {
	for {
		token := tokenutil.Gen128Base64()
		if _, ok := r.offers[token]; !ok {
			if _, ok := r.requests[token]; !ok {
				if _, ok := r.providers[token]; !ok {
					return token
				}
			}
		}
	}
}

// addOffer registers an offered capability and returns its token. It takes
// ownership of client: the caller must not Release it after a successful add.
// The descriptor and display info are copied, so the caller's message may be
// reused immediately.
func (r *powerboxRegistries) addOffer(
	b powerboxBindings,
	perms []bool,
	descriptor pb.PowerboxDescriptor,
	display pb.PowerboxDisplayInfo,
	client capnp.Client,
) (string, error) {
	descCopy, err := copyDescriptor(descriptor)
	if err != nil {
		return "", err
	}
	displayCopy, err := copyDisplayInfo(display)
	if err != nil {
		return "", err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.sweepLocked(now)

	token := r.newToken()
	r.offers[token] = &offerEntry{
		bindings:   b,
		perms:      append([]bool(nil), perms...),
		descriptor: descCopy,
		display:    displayCopy,
		cap:        client,
		created:    now,
		expires:    now.Add(powerboxTokenTTL),
	}
	return token, nil
}

// takeOffer removes an offer and hands it to the caller, who takes ownership of
// its capability. A token whose bindings do not match is refused without
// consuming the entry: the token is a bearer secret, and letting a wrong
// session spend it would hand anyone who guesses a token a denial of service
// against the offer's owner. For the rightful session the offer is single use.
func (r *powerboxRegistries) takeOffer(token string, b powerboxBindings) (*offerEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(r.now())

	entry, ok := r.offers[token]
	if !ok || !entry.bindings.matches(b) {
		return nil, ErrPowerboxTokenInvalid
	}
	delete(r.offers, token)
	return entry, nil
}

// addRequest registers the capability the user picked for a requesting grain
// and returns its token. Like addOffer it takes ownership of client.
func (r *powerboxRegistries) addRequest(
	b powerboxBindings,
	query []pb.PowerboxDescriptor,
	client capnp.Client,
) (string, error) {
	return r.addRequestKind(b, query, client, false)
}

// addRequestKind is addRequest with the capability-kind flag that decides
// whether a claim mask can attenuate it through the UiView membrane (M17-13).
func (r *powerboxRegistries) addRequestKind(
	b powerboxBindings,
	query []pb.PowerboxDescriptor,
	client capnp.Client,
	isUiView bool,
) (string, error) {
	queryCopy := make([]pb.PowerboxDescriptor, 0, len(query))
	for _, descriptor := range query {
		descCopy, err := copyDescriptor(descriptor)
		if err != nil {
			return "", err
		}
		queryCopy = append(queryCopy, descCopy)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.sweepLocked(now)

	token := r.newToken()
	r.requests[token] = &requestEntry{
		bindings: b,
		query:    queryCopy,
		cap:      client,
		expires:  now.Add(powerboxTokenTTL),
		isUiView: isUiView,
	}
	return token, nil
}

// takeRequest exchanges a request token for its capability. For the bound
// session it is single use: the entry is removed even when the caller's later
// work fails, so a leaked token cannot be replayed. A token presented with
// different bindings is refused and left in place, so guessing a token does not
// destroy the rightful session's request. The caller takes ownership of the
// capability.
func (r *powerboxRegistries) takeRequest(token string, b powerboxBindings) (*requestEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(r.now())

	entry, ok := r.requests[token]
	if !ok || !entry.bindings.matches(b) {
		return nil, ErrPowerboxTokenInvalid
	}
	delete(r.requests, token)
	return entry, nil
}

// addProviderSession registers an open provider UI session and returns its
// opaque id. The query descriptors and offer descriptor are copied into a
// message the registry owns, like offer/request entries.
func (r *powerboxRegistries) addProviderSession(ps providerSession) (string, error) {
	queryCopy := make([]pb.PowerboxDescriptor, 0, len(ps.query))
	for _, desc := range ps.query {
		c, err := copyDescriptor(desc)
		if err != nil {
			return "", err
		}
		queryCopy = append(queryCopy, c)
	}
	offerCopy, err := copyDescriptor(ps.offerDescriptor)
	if err != nil {
		return "", err
	}
	ps.query = queryCopy
	ps.offerDescriptor = offerCopy

	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.sweepLocked(now)
	id := r.newToken()
	ps.id = id
	ps.expires = now.Add(powerboxTokenTTL)
	r.providers[id] = &ps
	return id, nil
}

// lookupProviderSession validates an open provider session against the
// caller's binding and provider grain and returns a value copy. It never
// consumes the session: closing is an explicit action.
func (r *powerboxRegistries) lookupProviderSession(
	id string,
	b powerboxBindings,
	requestingGrain types.GrainID,
) (providerSession, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(r.now())
	ps, ok := r.providers[id]
	if !ok || !ps.bindings.matches(b) {
		return providerSession{}, false
	}
	if ps.requestingGrain != requestingGrain {
		return providerSession{}, false
	}
	return *ps, true
}

// closeProviderSession removes a provider session bound to the caller and
// releases every request entry it still had outstanding, then pushes a
// done:true frame to the owning shell. Unknown or foreign ids are a no-op.
func (r *powerboxRegistries) closeProviderSession(
	id string,
	accountID types.AccountID,
	sessionID string,
) bool {
	r.mu.Lock()
	ps, ok := r.providers[id]
	if !ok || ps.bindings.accountID != accountID || ps.bindings.sessionID != sessionID {
		r.mu.Unlock()
		return false
	}
	closed := r.dropProviderLocked(ps)
	r.mu.Unlock()
	_ = closed
	return true
}

// dropProviderLocked removes one provider session and releases the request
// entries it minted. The caller holds r.mu.
func (r *powerboxRegistries) dropProviderLocked(ps *providerSession) bool {
	delete(r.providers, ps.id)
	for _, token := range ps.mintedTokens {
		if entry, ok := r.requests[token]; ok {
			delete(r.requests, token)
			entry.release()
		}
	}
	ps.mintedTokens = nil
	r.emitBridgeLocked(ps.bindings.accountID, ps.bindings.sessionID, "powerboxFulfilled", map[string]any{
		"type":       "powerboxFulfilled",
		"sessionId":  ps.id,
		"queryIndex": ps.queryIndex,
		"done":       true,
	})
	return true
}

// appendProviderMintedToken records a request token on an open provider
// session so closing or expiry can release it if it is never claimed.
func (r *powerboxRegistries) appendProviderMintedToken(id, token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ps, ok := r.providers[id]; ok {
		ps.mintedTokens = append(ps.mintedTokens, token)
	}
}

// peekOfferForShell returns a new reference to an offer's capability and a
// copy of its descriptor without consuming the offer (offer provider sessions
// need the capability when their newOfferSession starts; only accept or
// dismiss consumes the token).
func (r *powerboxRegistries) peekOfferForShell(
	token string,
	accountID types.AccountID,
	sessionID string,
) (capnp.Client, pb.PowerboxDescriptor, pb.PowerboxDisplayInfo, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(r.now())
	entry, ok := r.offers[token]
	if !ok || entry.bindings.accountID != accountID || entry.bindings.sessionID != sessionID {
		return capnp.Client{}, pb.PowerboxDescriptor{}, pb.PowerboxDisplayInfo{}, false
	}
	descCopy, err := copyDescriptor(entry.descriptor)
	if err != nil {
		return capnp.Client{}, pb.PowerboxDescriptor{}, pb.PowerboxDisplayInfo{}, false
	}
	displayCopy, err := copyDisplayInfo(entry.display)
	if err != nil {
		return capnp.Client{}, pb.PowerboxDescriptor{}, pb.PowerboxDisplayInfo{}, false
	}
	return entry.cap.AddRef(), descCopy, displayCopy, true
}

// offerDescriptorForShell returns a copy of an offer's descriptor without
// consuming the offer, for the offer modal's provider choices listing.
func (r *powerboxRegistries) offerDescriptorForShell(
	token string,
	accountID types.AccountID,
	sessionID string,
) (pb.PowerboxDescriptor, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(r.now())
	entry, ok := r.offers[token]
	if !ok || entry.bindings.accountID != accountID || entry.bindings.sessionID != sessionID {
		return pb.PowerboxDescriptor{}, false
	}
	descCopy, err := copyDescriptor(entry.descriptor)
	if err != nil {
		return pb.PowerboxDescriptor{}, false
	}
	return descCopy, true
}

// subscribeBridge registers one SSE client's channel for server-pushed frames.
func (r *powerboxRegistries) subscribeBridge(
	accountID types.AccountID,
	sessionID string,
	ch chan bridgeEvent,
) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextBridgeSub++
	id := r.nextBridgeSub
	r.bridgeSubs[id] = &bridgeEventSub{accountID: accountID, sessionID: sessionID, ch: ch}
	return id
}

func (r *powerboxRegistries) unsubscribeBridge(id uint64) {
	r.mu.Lock()
	delete(r.bridgeSubs, id)
	r.mu.Unlock()
}

// emitBridgeLocked marshals a typed frame and delivers it to every SSE client
// of the same account and user session without blocking. The caller holds
// r.mu.
func (r *powerboxRegistries) emitBridgeLocked(
	accountID types.AccountID,
	sessionID string,
	name string,
	payload any,
) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	ev := bridgeEvent{name: name, data: data}
	for _, sub := range r.bridgeSubs {
		if sub.accountID == accountID && sub.sessionID == sessionID {
			select {
			case sub.ch <- ev:
			default:
			}
		}
	}
}

// emitBridge delivers a typed frame to a shell's SSE clients, locking first.
func (r *powerboxRegistries) emitBridge(
	accountID types.AccountID,
	sessionID string,
	name string,
	payload any,
) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.emitBridgeLocked(accountID, sessionID, name, payload)
}

// sweep removes and releases every expired entry. It is called by lookups and
// by the periodic sweeper.
func (r *powerboxRegistries) sweep() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(r.now())
}

func (r *powerboxRegistries) sweepLocked(now time.Time) {
	for token, entry := range r.offers {
		if !now.Before(entry.expires) {
			delete(r.offers, token)
			entry.release()
		}
	}
	for token, entry := range r.requests {
		if !now.Before(entry.expires) {
			delete(r.requests, token)
			entry.release()
		}
	}
	for _, ps := range r.providers {
		if !now.Before(ps.expires) {
			r.dropProviderLocked(ps)
		}
	}
}

// releaseAll drops every entry and releases its capability. It runs when the
// server shuts down so a container is not kept alive by an outstanding offer.
func (r *powerboxRegistries) releaseAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for token, entry := range r.offers {
		delete(r.offers, token)
		entry.release()
	}
	for token, entry := range r.requests {
		delete(r.requests, token)
		entry.release()
	}
	for _, ps := range r.providers {
		delete(r.providers, ps.id)
		for _, token := range ps.mintedTokens {
			if entry, ok := r.requests[token]; ok {
				delete(r.requests, token)
				entry.release()
			}
		}
		ps.mintedTokens = nil
	}
	for id, sub := range r.subs {
		delete(r.subs, id)
		if sub.events.IsValid() {
			sub.events.Release()
		}
	}
	for id := range r.bridgeSubs {
		delete(r.bridgeSubs, id)
	}
}

// sweepLoop releases expired entries until ctx is cancelled.
func (r *powerboxRegistries) sweepLoop(ctx context.Context) {
	ticker := time.NewTicker(powerboxSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.sweep()
		}
	}
}

// copyDescriptor duplicates a descriptor into a message the registry owns.
// The zero value (a null descriptor) is not an error: a caller may register a
// capability with no descriptor. Such an entry matches no query at all, because
// DescriptorMatches refuses an invalid descriptor rather than reading it as an
// empty tag list.
func copyDescriptor(src pb.PowerboxDescriptor) (pb.PowerboxDescriptor, error) {
	if !src.IsValid() {
		return pb.PowerboxDescriptor{}, nil
	}
	_, seg := capnp.NewSingleSegmentMessage(nil)
	dst, err := capnp.NewStruct(seg, capnp.Struct(src).Size())
	if err != nil {
		return pb.PowerboxDescriptor{}, err
	}
	if err := dst.CopyFrom(capnp.Struct(src)); err != nil {
		return pb.PowerboxDescriptor{}, err
	}
	return pb.PowerboxDescriptor(dst), nil
}

func copyDisplayInfo(src pb.PowerboxDisplayInfo) (pb.PowerboxDisplayInfo, error) {
	if !src.IsValid() {
		return pb.PowerboxDisplayInfo{}, nil
	}
	_, seg := capnp.NewSingleSegmentMessage(nil)
	dst, err := capnp.NewStruct(seg, capnp.Struct(src).Size())
	if err != nil {
		return pb.PowerboxDisplayInfo{}, err
	}
	if err := dst.CopyFrom(capnp.Struct(src)); err != nil {
		return pb.PowerboxDisplayInfo{}, err
	}
	return pb.PowerboxDisplayInfo(dst), nil
}

// subscribe registers a shell connection's ServerEvents sink and returns the
// id the connection uses to remove it. The registry holds its own reference to
// events: the capability is served by this process, so it would never drop its
// last external reference on its own, and a delivery must be able to call it
// without racing the connection's teardown. connSubs.close() is what releases
// the reference, when the connection closes.
func (r *powerboxRegistries) subscribe(
	accountID types.AccountID,
	sessionID string,
	events external.ServerEvents,
) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSub++
	id := r.nextSub
	r.subs[id] = &powerboxEventSub{
		accountID: accountID,
		sessionID: sessionID,
		events:    events,
	}
	return id
}

// unsubscribe drops one subscription and releases its capability. It is
// idempotent, so a connection that closes after the server shut down (which
// releases every subscription) does not double-release.
func (r *powerboxRegistries) unsubscribe(id uint64) {
	r.mu.Lock()
	sub, ok := r.subs[id]
	delete(r.subs, id)
	r.mu.Unlock()
	if ok && sub.events.IsValid() {
		sub.events.Release()
	}
}

// connSubs is one _capnp-api connection's set of event subscriptions. The
// registry must hold its own reference to a ServerEvents sink it will call, and
// a capability served by this process never sees its last external reference
// drop while that reference is held; the connection therefore unsubscribes
// explicitly when it closes, rather than relying on a Shutdown callback.
type connSubs struct {
	srv  *server
	sess session.UserSession

	mu     sync.Mutex
	ids    []uint64
	closed bool
}

func newConnSubs(srv *server, sess session.UserSession) *connSubs {
	return &connSubs{srv: srv, sess: sess}
}

// subscribe registers sink for offers addressed to this connection's account
// and user session. It takes ownership of sink on success: the registry
// releases it through unsubscribe.
func (c *connSubs) subscribe(sink external.ServerEvents) error {
	if c.sess.Credential.Type == "" {
		sink.Release()
		return ErrNotLoggedIn
	}
	tx, err := c.srv.db.BeginWrite()
	if err != nil {
		sink.Release()
		return err
	}
	defer tx.Rollback()
	accountID, err := tx.CredentialAccount(c.sess.Credential)
	if err != nil {
		sink.Release()
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		// The connection is already gone; there is nothing to deliver to.
		sink.Release()
		return nil
	}
	id := c.srv.powerbox.subscribe(accountID, session.IDKey(c.sess.SessionID), sink)
	c.ids = append(c.ids, id)
	return nil
}

// close removes every subscription this connection registered and releases
// their capabilities. It is safe to call twice.
func (c *connSubs) close() {
	c.mu.Lock()
	ids := c.ids
	c.ids = nil
	c.closed = true
	c.mu.Unlock()
	for _, id := range ids {
		c.srv.powerbox.unsubscribe(id)
	}
}

// deliverOffer pushes an offer to every shell connection subscribed under the
// offering session. It runs outside the registry lock because each push is an
// RPC, and it never fails the app's SessionContext.offer call: the
// registration is what the offer consists of, and pendingOffers is the
// catch-up path for a shell that was not listening (a reload, a tab opened
// later, a push that failed). The token never appears in the log.
func (r *powerboxRegistries) deliverOffer(
	ctx context.Context,
	token string,
	b powerboxBindings,
	lg *slog.Logger,
) {
	r.mu.Lock()
	var (
		targets []external.ServerEvents
		snap    *offerSnapshot
	)
	if entry, ok := r.offers[token]; ok {
		s := entry.snapshot(token)
		snap = &s
		for _, sub := range r.subs {
			if sub.accountID == b.accountID && sub.sessionID == b.sessionID && sub.events.IsValid() {
				targets = append(targets, sub.events.AddRef())
			}
		}
	}
	r.mu.Unlock()

	if snap == nil {
		// Accepted, dismissed or expired while this goroutine was queued.
		return
	}
	for _, events := range targets {
		fut, rel := events.Offer(ctx, func(p external.ServerEvents_offer_Params) error {
			info, err := p.NewOffer()
			if err != nil {
				return err
			}
			return setOfferInfo(info, *snap)
		})
		_, err := fut.Struct()
		rel()
		events.Release()
		if err != nil && lg != nil {
			lg.Warn("powerbox offer could not be delivered to a shell",
				"grain", string(b.grainID), "error", err)
		}
	}
}

// pendingOffers snapshots the offers still waiting for one shell session,
// oldest first. Map iteration order is random, so the order is imposed here
// (creation time, then token as a tie-break for two offers in the same
// nanosecond); the shell renders them in that order.
func (r *powerboxRegistries) pendingOffers(
	accountID types.AccountID,
	sessionID string,
) []offerSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(r.now())

	var out []offerSnapshot
	for token, entry := range r.offers {
		if entry.bindings.accountID != accountID || entry.bindings.sessionID != sessionID {
			continue
		}
		out = append(out, entry.snapshot(token))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].created.Equal(out[j].created) {
			return out[i].created.Before(out[j].created)
		}
		return out[i].token < out[j].token
	})
	return out
}

// takeOfferForShell consumes an offer presented on the user's shell
// connection. Unlike takeOffer it does not check the grain: the shell's
// connection carries no grain id, and the offering grain is a fact the
// registry already stores (and uses for the keyring attach). The account and
// user session must match, which is what binds a token to "this user, in this
// browser session"; a mismatch leaves the entry in place, so a guessed token
// cannot cancel the offer its owner is looking at.
func (r *powerboxRegistries) takeOfferForShell(
	token string,
	accountID types.AccountID,
	sessionID string,
) (*offerEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(r.now())

	entry, ok := r.offers[token]
	if !ok || entry.bindings.accountID != accountID || entry.bindings.sessionID != sessionID {
		return nil, ErrPowerboxTokenInvalid
	}
	delete(r.offers, token)
	return entry, nil
}

// offerSnapshot is the data half of an offer, copied out so delivery and
// listing can run without the registry lock. The capnp structs stay valid for
// as long as anything references them (only the capability is released by
// release), which is what makes the copy safe.
type offerSnapshot struct {
	token      string
	bindings   powerboxBindings
	descriptor pb.PowerboxDescriptor
	display    pb.PowerboxDisplayInfo
	created    time.Time
	kind       string
	providerID string
	quality    string
}

func (e *offerEntry) snapshot(token string) offerSnapshot {
	return offerSnapshot{
		token:      token,
		bindings:   e.bindings,
		descriptor: e.descriptor,
		display:    e.display,
		created:    e.created,
		kind:       "provider-grain",
		providerID: "grain:" + string(e.bindings.grainID),
		quality:    offerQualityName(e.descriptor),
	}
}

// offerQualityName returns the descriptor's match quality as a name (never the
// numeric enum value).
func offerQualityName(descriptor pb.PowerboxDescriptor) string {
	if !descriptor.IsValid() {
		return "acceptable"
	}
	switch descriptor.Quality() {
	case pb.PowerboxDescriptor_MatchQuality_preferred:
		return "preferred"
	case pb.PowerboxDescriptor_MatchQuality_unacceptable:
		return "unacceptable"
	default:
		return "acceptable"
	}
}

// setOfferInfo copies a snapshot into the offer an OfferInfo message carries.
// Every Set copies: nothing in dst points into the registry's message.
func setOfferInfo(dst external.OfferInfo, s offerSnapshot) error {
	if err := dst.SetToken(s.token); err != nil {
		return err
	}
	if err := dst.SetGrainId(string(s.bindings.grainID)); err != nil {
		return err
	}
	if err := dst.SetKind(s.kind); err != nil {
		return err
	}
	if err := dst.SetProviderId(s.providerID); err != nil {
		return err
	}
	if err := dst.SetQuality(s.quality); err != nil {
		return err
	}
	if s.display.IsValid() {
		title, err := s.display.Title()
		if err != nil {
			return err
		}
		if err := dst.SetTitle(title); err != nil {
			return err
		}
		verb, err := s.display.VerbPhrase()
		if err != nil {
			return err
		}
		if err := dst.SetVerbPhrase(verb); err != nil {
			return err
		}
		description, err := s.display.Description()
		if err != nil {
			return err
		}
		if err := dst.SetDescription(description); err != nil {
			return err
		}
	}
	if s.descriptor.IsValid() {
		tags, err := s.descriptor.Tags()
		if err != nil {
			return err
		}
		out, err := dst.NewTags(int32(tags.Len()))
		if err != nil {
			return err
		}
		for i := 0; i < tags.Len(); i++ {
			if err := out.Set(i, tags.At(i)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Events implements ExternalApi.events: the shell hands over a capability that
// implements ServerEvents, and the server pushes offers to it until the
// connection closes (server.go drops the subscription then). A push that
// happens while no shell is subscribed is not replayed; the shell fetches
// pendingOffers after subscribing.
func (api externalApiImpl) Events(ctx context.Context, p external.ExternalApi_events) error {
	if api.userSession.Credential.Type == "" {
		return ErrNotLoggedIn
	}
	if api.subs == nil {
		return errors.New("events: this connection cannot receive server events")
	}
	sink := p.Args().Events()
	if !sink.IsValid() {
		return errors.New("events: no ServerEvents capability to subscribe")
	}
	return api.subs.subscribe(sink.AddRef())
}

// PendingOffers implements ExternalApi.pendingOffers: the catch-up path for a
// shell that subscribed after an offer was registered (a reload). It lists
// only offers bound to the caller's account and user session.
func (api externalApiImpl) PendingOffers(ctx context.Context, p external.ExternalApi_pendingOffers) error {
	if api.userSession.Credential.Type == "" {
		return ErrNotLoggedIn
	}
	return exn.Try0(func(throw exn.Thrower) {
		accountID, err := api.accountID()
		throw(err)
		offers := api.server.powerbox.pendingOffers(
			accountID, session.IDKey(api.userSession.SessionID),
		)
		results, err := p.AllocResults()
		throw(err)
		dst, err := results.NewOffers(int32(len(offers)))
		throw(err)
		for i, offer := range offers {
			if err := setOfferInfo(dst.At(i), offer); err != nil {
				throw(err)
			}
		}
	})
}

// accountID resolves the caller's account without creating one. The shell
// connection always carries a live cookie (the guest identity is minted before
// the websocket upgrade), so an empty credential is checked by the callers.
func (api externalApiImpl) accountID() (types.AccountID, error) {
	tx, err := api.server.db.BeginWrite()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	return tx.CredentialAccount(api.userSession.Credential)
}

// errPowerboxUnknownOfferAction is returned for an offer action other than
// add, open, save or dismiss. The token is not consumed: an invalid request
// must not let a wrong action discard the user's offer.
var errPowerboxUnknownOfferAction = errors.New("unknown offer action")

// resolveShellOffer is the shared body of ExternalApi.acceptOffer,
// acceptOfferInto and the shell bridge's accept endpoint. It consumes the
// offer for the caller's account and user session, releases its capability on
// every outcome, and returns the view id to open (empty for dismiss, save and
// target attachment). A refusal for the wrong account or session leaves the
// registration in place (takeOfferForShell).
//
// A non-empty targetGrainID attaches the offered view to that grain as a
// grain-owned sturdyRef instead of the account keyring (M17-13: add/save
// only; the target must be a live grain owned by the caller other than the
// offering grain, and the offered capability must be a UiView).
func resolveShellOffer(
	ctx context.Context,
	srv *server,
	accountID types.AccountID,
	sessionID string,
	token, action, targetGrainID string,
) (types.ViewID, error) {
	switch action {
	case "dismiss":
		// Nothing to persist or attach.
	case "add", "open", "save":
	default:
		return "", errPowerboxUnknownOfferAction
	}
	// Reject an incompatible action/target pair before consuming the offer:
	// an invalid request must not discard the user's offer.
	if targetGrainID != "" && action != "add" && action != "save" {
		return "", powerboxValidationError{
			msg: "a target grain can only be used with add or save",
		}
	}

	entry, err := srv.powerbox.takeOfferForShell(token, accountID, sessionID)
	if err != nil {
		return "", err
	}
	// Every outcome below releases the registration's capability.
	defer entry.release()

	if action == "dismiss" {
		return "", nil
	}

	// The permission set to store is the app's current list. The offer
	// carries the requiredPermissions the app passed, whose length is
	// that list; fall back to the grain's cached ViewInfo when an app
	// offered with an empty set.
	permissionCount := len(entry.perms)
	if permissionCount == 0 {
		permissionCount, err = grainPermissionCount(srv.db, entry.bindings.grainID)
		if err != nil {
			return "", err
		}
	}

	view := entry.cap.AddRef()
	defer view.Release()
	persist := grain.AppPersistent(view.AddRef())
	defer persist.Release()
	fut, rel := persist.Save(ctx, nil)
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		return "", err
	}

	if targetGrainID != "" {
		if err := attachOfferToTargetGrain(
			ctx, srv, accountID, entry, targetGrainID, res, permissionCount,
		); err != nil {
			return "", err
		}
		// A target attachment lives in the target grain's capability
		// list, not the account keyring; the shell does not navigate.
		return "", nil
	}

	id, err := attachView(
		ctx, srv, accountID, entry.bindings.grainID, res, permissionCount,
		"ExternalApi.acceptOffer",
	)
	if err != nil {
		return "", err
	}
	if action == "save" {
		// "Saved for later" is a keyring entry like "add", minus the
		// navigation; the shell does not open it.
		return "", nil
	}
	return id, nil
}

// attachOfferToTargetGrain implements accepting an offer into a chosen owned
// grain (M17-13). It validates the target (owned by the calling account, live,
// not the offering grain, accessible to the caller), the source (live, object
// saved by the source, offered capability is a UiView), and stores one
// grain-owned sturdyRef row owner=target, grainId=source with the user's live
// grant on the source as the permission cap. A repeat acceptance for the same
// (target, source, object) reuses the row and intersects the cap, never
// widening it. The caller consumes and releases the offer entry.
func attachOfferToTargetGrain(
	ctx context.Context,
	srv *server,
	accountID types.AccountID,
	entry *offerEntry,
	targetGrainID string,
	res grain.AppPersistent_save_Results,
	permissionCount int,
) error {
	sourceGrain := entry.bindings.grainID
	targetGrain := types.GrainID(targetGrainID)
	if targetGrain == sourceGrain {
		return powerboxValidationError{
			msg: "the target grain must be different from the offering grain",
		}
	}
	if !powerboxcommon.DescriptorIsUiView(entry.descriptor) {
		return powerboxValidationError{
			msg: "only a UiView can be attached to another grain",
		}
	}

	oidPtr, err := res.ObjectId()
	if err != nil {
		return exc.WrapError("ExternalApi.acceptOffer", err)
	}
	objectID := oidPtr.Struct()
	if !objectID.IsValid() {
		return exc.New(exc.Failed, "ExternalApi.acceptOffer",
			"the app returned an object id that is not a struct; Tempest can only attach saved struct views")
	}
	objectID, err = copyCapnpStruct(objectID)
	if err != nil {
		return exc.WrapError("ExternalApi.acceptOffer", err)
	}

	// Read transaction: every ownership/visibility check and the existing
	// attachment lookup happen before any write.
	rtx, err := srv.db.BeginTx(ctx)
	if err != nil {
		return err
	}
	owner, err := rtx.GrainOwner(targetGrain)
	if err != nil {
		rtx.Rollback()
		return exc.New(exc.Failed, "ExternalApi.acceptOffer",
			"you do not have access to the target grain")
	}
	if owner != accountID {
		rtx.Rollback()
		return powerboxValidationError{msg: "the target grain must be owned by you"}
	}
	if trashed, err := rtx.GrainTrashed(targetGrain); err != nil {
		rtx.Rollback()
		return err
	} else if trashed {
		rtx.Rollback()
		return powerboxValidationError{msg: "the target grain is in the trash"}
	}
	if trashed, err := rtx.GrainTrashed(sourceGrain); err != nil {
		rtx.Rollback()
		return err
	} else if trashed {
		rtx.Rollback()
		return powerboxValidationError{msg: "the offering grain is in the trash"}
	}
	if _, _, err := lookupPermissions(rtx, accountID, targetGrain); err != nil {
		rtx.Rollback()
		return powerboxValidationError{msg: "you do not have access to the target grain"}
	}
	if _, found, err := rtx.FindGrainObjectRef(sourceGrain, sourceGrain, objectID); err != nil {
		rtx.Rollback()
		return err
	} else if !found {
		rtx.Rollback()
		return exc.New(exc.Failed, "ExternalApi.acceptOffer",
			"this view has not been saved by the grain; call SandstormApi.save on it (AppPersistent.save) before offering or opening it")
	}
	live, err := resolvePermissions(rtx, accountID, sourceGrain, permissionCount)
	if errors.Is(err, ErrNoAccess) {
		rtx.Rollback()
		return exc.New(exc.Failed, "ExternalApi.acceptOffer",
			"you no longer have access to this grain")
	}
	if err != nil {
		rtx.Rollback()
		return err
	}
	existing, found, err := rtx.FindGrainObjectRef(targetGrain, sourceGrain, objectID)
	if err != nil {
		rtx.Rollback()
		return err
	}
	rtx.Rollback()

	if found {
		newCap := live
		oldCap := parsePermissionsString(existing.AttenuatedPermissions)
		if len(oldCap) > 0 {
			newCap = intersectPermissions(oldCap, live)
			if len(newCap) < permissionCount {
				padded := make([]bool, permissionCount)
				copy(padded, newCap)
				newCap = padded
			}
		}
		wtx, err := srv.db.BeginWriteTx(ctx)
		if err != nil {
			return err
		}
		if err := wtx.UpdateGrainAttachmentAttenuation(
			targetGrain, sourceGrain, objectID, permissionsString(newCap),
		); err != nil {
			wtx.Rollback()
			return err
		}
		return wtx.Commit()
	}

	label := ""
	if entry.display.IsValid() {
		if title, err := entry.display.Title(); err == nil {
			if text, err := title.DefaultText(); err == nil {
				label = text
			}
		}
	}
	token := tokenutil.Gen128Base64()
	sealed, err := srv.sessionStore.SealToken([]byte(token))
	if err != nil {
		return exc.WrapError("ExternalApi.acceptOffer", err)
	}
	wtx, err := srv.db.BeginWriteTx(ctx)
	if err != nil {
		return err
	}
	if _, err := wtx.SaveSturdyRef(
		database.SturdyRefKey{
			Token:     []byte(token),
			OwnerType: "grain",
			Owner:     types.AccountID(targetGrain),
		},
		database.SturdyRefValue{
			Expires:               time.Unix(math.MaxInt64, 0),
			GrainID:               sourceGrain,
			ObjectID:              objectID,
			Label:                 label,
			SealedToken:           sealed,
			AttenuatedPermissions: permissionsString(live),
		},
	); err != nil {
		wtx.Rollback()
		return err
	}
	return wtx.Commit()
}

// AcceptOffer implements ExternalApi.acceptOffer. Every accepted or dismissed
// offer is removed from the registry and its capability released, whatever the
// action's later steps do; a refusal for the wrong account or session leaves
// the registration in place (takeOfferForShell).
func (api externalApiImpl) AcceptOffer(ctx context.Context, p external.ExternalApi_acceptOffer) error {
	if api.userSession.Credential.Type == "" {
		return ErrNotLoggedIn
	}
	return exn.Try0(func(throw exn.Thrower) {
		token, err := p.Args().Token()
		throw(err)
		action, err := p.Args().Action()
		throw(err)

		accountID, err := api.accountID()
		throw(err)
		id, err := resolveShellOffer(
			ctx, api.server, accountID, session.IDKey(api.userSession.SessionID),
			token, action, "",
		)
		throw(err)

		results, err := p.AllocResults()
		throw(err)
		if len(id) == 0 {
			return
		}
		throw(results.SetViewId([]byte(id)))
	})
}

// AcceptOfferInto implements ExternalApi.acceptOfferInto (M17-13): like
// AcceptOffer, with an optional target grain that receives the offered view as
// a grain-owned attachment instead of the caller's account keyring.
func (api externalApiImpl) AcceptOfferInto(ctx context.Context, p external.ExternalApi_acceptOfferInto) error {
	if api.userSession.Credential.Type == "" {
		return ErrNotLoggedIn
	}
	return exn.Try0(func(throw exn.Thrower) {
		token, err := p.Args().Token()
		throw(err)
		action, err := p.Args().Action()
		throw(err)
		targetGrainID, err := p.Args().TargetGrainId()
		throw(err)

		accountID, err := api.accountID()
		throw(err)
		id, err := resolveShellOffer(
			ctx, api.server, accountID, session.IDKey(api.userSession.SessionID),
			token, action, targetGrainID,
		)
		throw(err)

		results, err := p.AllocResults()
		throw(err)
		if len(id) == 0 {
			return
		}
		throw(results.SetViewId([]byte(id)))
	})
}

// grainPermissionCount returns the length of the grain's cached ViewInfo
// permission list, or 0 when the grain has never been opened (then the app's
// list is unknown and the stored set is empty).
func grainPermissionCount(db database.DB, grainID types.GrainID) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	viewInfo, ok, err := tx.GrainViewInfo(grainID)
	if err != nil || !ok {
		return 0, err
	}
	perms, err := viewInfo.Permissions()
	if err != nil {
		return 0, err
	}
	return perms.Len(), nil
}

// beginPowerboxRequestForGrain registers pickedGrain's running MainView as the
// capability a requesting grain's app will claim. It is the shared body of
// ExternalApi.beginPowerboxRequest (which recovers pickedGrain from the
// controller capability the shell passed) and the shell bridge's request/begin
// endpoint (which names pickedGrain directly by id). Both ends must be the
// caller's: a shell can only offer what the user holds, and the token is
// claimable on the requesting grain.
//
// It returns an error whose message is user-facing, matching the capnp path.
// addRequest takes ownership of the view only on success; the view is released
// on the error path.
func beginPowerboxRequestForGrain(
	ctx context.Context,
	srv *server,
	accountID types.AccountID,
	sessionID string,
	requestingGrain, pickedGrain types.GrainID,
	descriptor pb.PowerboxDescriptor,
) (string, error) {
	if requestingGrain == "" {
		return "", errPowerboxNoRequestingGrain
	}
	if !capnp.Struct(descriptor).IsValid() {
		return "", errPowerboxNoDescriptor
	}
	if pickedGrain == "" {
		return "", errPowerboxNoPickedGrain
	}

	tx, err := srv.db.BeginTx(ctx)
	if err != nil {
		return "", err
	}
	_, _, permErr := lookupPermissions(tx, accountID, requestingGrain)
	if permErr != nil {
		tx.Rollback()
		return "", errPowerboxRequestingGrainAccess
	}
	_, _, permErr = lookupPermissions(tx, accountID, pickedGrain)
	tx.Rollback()
	if permErr != nil {
		return "", errPowerboxPickedGrainAccess
	}

	// The app will use the capability, so the picked grain has to be
	// running. Containers are started lazily; this is the first use, and it
	// wakes a sleeping grain (M17-10 R4) while the request is in flight.
	endStandby := srv.beginGrainActivity(pickedGrain)
	defer endStandby()
	view, err := srv.currentGrainView(ctx, pickedGrain)
	if err != nil {
		return "", err
	}

	token, err := srv.powerbox.addRequestKind(
		powerboxBindings{
			accountID: accountID,
			grainID:   requestingGrain,
			sessionID: sessionID,
		},
		[]pb.PowerboxDescriptor{descriptor},
		capnp.Client(view),
		true,
	)
	if err != nil {
		// addRequest did not take ownership on failure.
		view.Release()
		return "", err
	}
	return token, nil
}

var (
	errPowerboxRequestingGrainAccess = errors.New("you no longer have access to the requesting grain")
	errPowerboxPickedGrainAccess     = errors.New("you no longer have access to the picked grain")
)

// BeginPowerboxRequest implements ExternalApi.beginPowerboxRequest. The shell
// picked one of the caller's keyring entries for a requesting grain's iframe;
// this registers the picked grain's root UiView as the capability the app will
// receive, bound to (account, requesting grain, user session), and returns the
// single-use token the shell posts back to the iframe.
//
// The shell names the picked entry by its Controller capability, which is the
// only handle it holds for a keyring entry (external.UiView carries no
// Grain.UiView, see M4-04c's Implementation notes). The server recovers the
// grain id from its own controller implementation, the same way
// UiView.Keyring.attach does, and hands over the running container's MainView.
func (api externalApiImpl) BeginPowerboxRequest(ctx context.Context, p external.ExternalApi_beginPowerboxRequest) error {
	if api.userSession.Credential.Type == "" {
		return ErrNotLoggedIn
	}
	return exn.Try0(func(throw exn.Thrower) {
		args := p.Args()
		grainIDText, err := args.GrainId()
		throw(err)
		requestingGrain := types.GrainID(grainIDText)
		if requestingGrain == "" {
			throw(exc.New(exc.Failed, "ExternalApi.beginPowerboxRequest",
				"no requesting grain was named"))
		}
		descriptor, err := args.Descriptor()
		throw(err)
		if !capnp.Struct(descriptor).IsValid() {
			throw(exc.New(exc.Failed, "ExternalApi.beginPowerboxRequest",
				"no descriptor identifies the picked capability"))
		}
		if !args.HasCap() || !args.Cap().IsValid() {
			throw(exc.New(exc.Failed, "ExternalApi.beginPowerboxRequest",
				"no capability was picked"))
		}

		pickedGrain, ok := grainIDOfViewController(args.Cap())
		if !ok {
			// Release 1's candidates are the user's grains, and the shell
			// names one by its Controller. Anything else would need a
			// provenance rule this release does not have.
			throw(exc.New(exc.Failed, "ExternalApi.beginPowerboxRequest",
				"the picked capability is not one of this server's grains"))
		}

		accountID, err := api.accountID()
		throw(err)
		token, err := beginPowerboxRequestForGrain(
			ctx, api.server, accountID, session.IDKey(api.userSession.SessionID),
			requestingGrain, pickedGrain, descriptor,
		)
		throw(err)

		results, err := p.AllocResults()
		throw(err)
		throw(results.SetToken(token))
	})
}

// BeginNetworkCapabilityRequest implements
// ExternalApi.beginNetworkCapabilityRequest (M4-09b). An `IpNetwork` cannot
// travel the beginPowerboxRequest path: the shell has no host-implemented
// capability to pass, and the picker's candidates are the user's grains. So the
// shell names the requesting grain and the hosts the user approved, and the
// server registers an ipNetworkImpl as the capability the app will claim.
//
// Everything the user approved is checked here, once, at approval time: the
// syntax of each entry, the caller's access to the grain, and M4-09a's policy
// (so loopback, private ranges and the server's own addresses can never be
// approved). The capability re-checks the policy on every call (R7), so this
// check is not the only one.
func (api externalApiImpl) BeginNetworkCapabilityRequest(ctx context.Context, p external.ExternalApi_beginNetworkCapabilityRequest) error {
	if api.userSession.Credential.Type == "" {
		return ErrNotLoggedIn
	}
	return exn.Try0(func(throw exn.Thrower) {
		args := p.Args()
		grainIDText, err := args.GrainId()
		throw(err)
		grainID := types.GrainID(grainIDText)
		hostList, err := args.Hosts()
		throw(err)
		hosts := make([]string, 0, hostList.Len())
		for i := 0; i < hostList.Len(); i++ {
			host, err := hostList.At(i)
			throw(err)
			hosts = append(hosts, host)
		}

		accountID, err := api.accountID()
		throw(err)
		token, err := beginNetworkCapabilityRequestForGrain(
			ctx, api.server, accountID, session.IDKey(api.userSession.SessionID),
			grainID, hosts,
		)
		throw(err)

		results, err := p.AllocResults()
		throw(err)
		throw(results.SetToken(token))
	})
}

// beginNetworkCapabilityRequestForGrain is the shared body of
// ExternalApi.beginNetworkCapabilityRequest and the shell bridge's
// request/network endpoint. Host syntax, the caller's live access to the
// requesting grain and M4-09a's policy are all checked before the capability
// is registered; the capability re-checks the policy on every call (R7).
func beginNetworkCapabilityRequestForGrain(
	ctx context.Context,
	srv *server,
	accountID types.AccountID,
	sessionID string,
	grainID types.GrainID,
	hosts []string,
) (string, error) {
	if grainID == "" {
		return "", errPowerboxNoRequestingGrain
	}
	allowlist, err := newIPHostAllowlist(hosts)
	if err != nil {
		return "", powerboxValidationError{msg: err.Error()}
	}

	// The grant is made against the grain the app asked from, so the
	// caller must still hold it.
	tx, err := srv.db.BeginTx(ctx)
	if err != nil {
		return "", err
	}
	_, _, permErr := lookupPermissions(tx, accountID, grainID)
	tx.Rollback()
	if permErr != nil {
		return "", errPowerboxRequestingGrainAccess
	}

	// Bound the check: a name is resolved here, and a hung resolver must
	// not hang the RPC. The same bound the dialer uses.
	checkCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	err = allowlist.checkWithPolicy(checkCtx, srv.ipNet)
	cancel()
	if err != nil {
		return "", powerboxValidationError{msg: err.Error()}
	}

	impl := ipNetworkImpl{
		server:    srv,
		grainID:   grainID,
		accountID: accountID,
		sessionID: sessionID,
		hosts:     allowlist,
	}
	client := capnp.Client(ip.IpNetwork_ServerToClient(impl))
	token, err := srv.powerbox.addRequest(
		powerboxBindings{
			accountID: accountID,
			grainID:   grainID,
			sessionID: sessionID,
		},
		// No query descriptor: the approval is the host list, and nothing
		// reads a descriptor for a platform-served capability.
		nil,
		client,
	)
	if err != nil {
		// addRequest did not take ownership on failure.
		client.Release()
		return "", err
	}
	return token, nil
}

// grainIDOfViewController recovers the grain id from a UiView.Controller
// capability served by this process. The shell has no other handle on a
// keyring entry, and a capability from another server cannot be mapped to a
// local grain.
func grainIDOfViewController(c capnp.Client) (types.GrainID, bool) {
	snapshot := c.Snapshot()
	defer snapshot.Release()
	srv, ok := cpserver.IsServer(snapshot.Brand())
	if !ok {
		return "", false
	}
	ctrl, ok := srv.(uiViewControllerImpl)
	if !ok || ctrl.GrainID == "" {
		return "", false
	}
	return ctrl.GrainID, true
}

// currentGrainView returns the running container's MainView as a UiView,
// starting the container if it is not already up. The caller owns the returned
// client.
func (s *server) currentGrainView(ctx context.Context, grainID types.GrainID) (grain.UiView, error) {
	var (
		view grain.UiView
		err  error
	)
	s.state.With(func(st *serverState) {
		var c container.Container
		c, err = st.containers.Get(ctx, s.log, s.db, grainID)
		if err != nil {
			return
		}
		view = grain.UiView(c.Bootstrap.AddRef())
	})
	return view, err
}
