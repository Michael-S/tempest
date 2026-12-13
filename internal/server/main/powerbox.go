package servermain

import (
	"context"
	"errors"
	"sync"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/capnp/external"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/tokenutil"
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

// ErrPowerboxNotImplemented is returned by the ExternalApi methods that
// M4-04b and M4-04c wire up. They exist on the interface because the schema is
// append-only and the shell's client is generated from it.
var ErrPowerboxNotImplemented = exc.New(exc.Unimplemented, "powerbox",
	"the powerbox offer and request paths are M4-04b/M4-04c")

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
}

func (e *requestEntry) release() {
	if e.cap.IsValid() {
		e.cap.Release()
	}
}

// powerboxRegistries holds the outstanding powerbox tokens for one server.
// Tokens live in memory only (R5): a restart invalidates them, which is fine
// at a ten-minute lifetime, and the database never sees a token until a later
// part persists a grant (as a hash).
type powerboxRegistries struct {
	mu       sync.Mutex
	now      func() time.Time
	offers   map[string]*offerEntry
	requests map[string]*requestEntry
}

func newPowerboxRegistries() *powerboxRegistries {
	return &powerboxRegistries{
		now:      time.Now,
		offers:   make(map[string]*offerEntry),
		requests: make(map[string]*requestEntry),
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
				return token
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

// Events implements ExternalApi.events. Delivery is M4-04b.
func (api externalApiImpl) Events(context.Context, external.ExternalApi_events) error {
	return ErrPowerboxNotImplemented
}

// AcceptOffer implements ExternalApi.acceptOffer. The keyring and save paths
// are M4-04b.
func (api externalApiImpl) AcceptOffer(context.Context, external.ExternalApi_acceptOffer) error {
	return ErrPowerboxNotImplemented
}

// BeginPowerboxRequest implements ExternalApi.beginPowerboxRequest. Minting
// request tokens from the shell is M4-04c.
func (api externalApiImpl) BeginPowerboxRequest(context.Context, external.ExternalApi_beginPowerboxRequest) error {
	return ErrPowerboxNotImplemented
}
