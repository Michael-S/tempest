package servermain

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/gorilla/mux"
	"zenhack.net/go/tempest/capnp/external"
	utilcp "zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/session"
)

// Shell bridge powerbox endpoints (M12-16).
//
// Powerbox has two directions: offers (grain -> shell) are pushed over an SSE
// stream or fetched with GET /shell/api/powerbox/offers and resolved with
// POST /shell/api/powerbox/offers/{token}/accept; requests (app iframe ->
// shell) are matched and begun with POST /shell/api/powerbox/requests/match,
// /begin and /network. The JS shell never sees or parses powerbox descriptor
// bytes: matching and decoding stay in Go using internal/common/powerbox, and
// the handlers share the capnp path's registry and helpers (resolveShellOffer,
// beginPowerboxRequestForGrain, beginNetworkCapabilityRequestForGrain).
//
// Offer and request tokens are bearer secrets: they are never logged and
// never echoed in an error message.

const (
	// shellEventStreamBuffer bounds the offers queued for one SSE client
	// between the registry delivery goroutine and the HTTP handler. A full
	// buffer drops the push; the client's reconnect catch-up is
	// GET /shell/api/powerbox/offers.
	shellEventStreamBuffer = 32

	// shellEventKeepaliveInterval is the SSE keepalive period.
	shellEventKeepaliveInterval = 25 * time.Second
)

// shellPowerboxOfferDTO is the JSON shape of a powerbox offer. Tags are
// lowercase 0x-prefixed 16-hex-digit strings: descriptor tag ids are uint64
// and would lose precision as JSON numbers.
type shellPowerboxOfferDTO struct {
	Token       string   `json:"token"`
	GrainID     string   `json:"grainId"`
	Title       string   `json:"title"`
	VerbPhrase  string   `json:"verbPhrase"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
}

type shellPendingOffersResponse struct {
	Offers []shellPowerboxOfferDTO `json:"offers"`
}

type shellAcceptOfferRequest struct {
	Action string `json:"action"`
}

type shellAcceptOfferResponse struct {
	ViewID string `json:"viewId,omitempty"`
}

// shellPowerboxCandidateDTO is one picker candidate: either a keyring grain
// whose cached matchRequests can fulfil a query entry, or the platform's own
// IP network capability (network:true, empty grainId and title).
type shellPowerboxCandidateDTO struct {
	GrainID    string `json:"grainId"`
	Title      string `json:"title"`
	Network    bool   `json:"network"`
	QueryIndex int    `json:"queryIndex"`
}

type shellPowerboxMatchRequest struct {
	Query []string `json:"query"`
}

type shellPowerboxMatchResponse struct {
	Candidates []shellPowerboxCandidateDTO `json:"candidates"`
}

type shellPowerboxBeginRequest struct {
	RequestingGrainID string   `json:"requestingGrainId"`
	PickedGrainID     string   `json:"pickedGrainId"`
	Query             []string `json:"query"`
	QueryIndex        int      `json:"queryIndex"`
}

type shellPowerboxNetworkRequest struct {
	RequestingGrainID string   `json:"requestingGrainId"`
	Hosts             []string `json:"hosts"`
}

type shellPowerboxTokenResponse struct {
	Token string `json:"token"`
}

// powerboxValidationError is a user-facing refusal of the request input (bad
// host syntax, a host the policy refuses, a missing grain id). It maps to
// 400 with its own message; unexpected failures stay 500 and are logged.
type powerboxValidationError struct {
	msg string
}

func (e powerboxValidationError) Error() string { return e.msg }

var (
	errPowerboxNoRequestingGrain = errors.New("no requesting grain was named")
	errPowerboxNoPickedGrain     = errors.New("no picked grain was named")
	errPowerboxNoDescriptor      = errors.New("no descriptor identifies the picked capability")
	errShellPowerboxBadQuery     = errors.New("malformed query")
)

// shellPowerboxErrorStatus maps a request-begin/network helper error to the
// bridge status contract. The second return is false when the error is
// internal (logged and reported generically).
func shellPowerboxErrorStatus(err error) (int, string, bool) {
	var validation powerboxValidationError
	switch {
	case errors.Is(err, errPowerboxRequestingGrainAccess),
		errors.Is(err, errPowerboxPickedGrainAccess):
		return http.StatusForbidden, err.Error(), true
	case errors.As(err, &validation):
		return http.StatusBadRequest, validation.Error(), true
	case errors.Is(err, errPowerboxNoRequestingGrain),
		errors.Is(err, errPowerboxNoPickedGrain),
		errors.Is(err, errPowerboxNoDescriptor):
		return http.StatusBadRequest, err.Error(), true
	default:
		return http.StatusInternalServerError, "", false
	}
}

// writeShellPowerboxRequestError writes the bridge error for a request
// begin/network helper failure, logging unexpected errors generically.
func (s *server) writeShellPowerboxRequestError(w http.ResponseWriter, action string, err error) {
	status, message, userFacing := shellPowerboxErrorStatus(err)
	if !userFacing {
		s.log.Error("shell "+action, "error", err)
		s.writeJSONError(w, status, "could not "+action)
		return
	}
	s.writeJSONError(w, status, message)
}

// shellLocalizedDefaultText reads the default text of a powerbox display
// string, with a missing string yielding "".
func shellLocalizedDefaultText(text utilcp.LocalizedText) string {
	if !text.IsValid() {
		return ""
	}
	value, err := text.DefaultText()
	if err != nil {
		return ""
	}
	return value
}

// shellPowerboxOfferFromSnapshot copies an offer snapshot into the plain-Go
// powerbox.Offer shape the DTO conversion uses.
func shellPowerboxOfferFromSnapshot(s offerSnapshot) powerbox.Offer {
	out := powerbox.Offer{
		Token:   s.token,
		GrainID: string(s.bindings.grainID),
	}
	if s.display.IsValid() {
		if title, err := s.display.Title(); err == nil {
			out.Title = shellLocalizedDefaultText(title)
		}
		if verb, err := s.display.VerbPhrase(); err == nil {
			out.VerbPhrase = shellLocalizedDefaultText(verb)
		}
		if description, err := s.display.Description(); err == nil {
			out.Description = shellLocalizedDefaultText(description)
		}
	}
	if s.descriptor.IsValid() {
		if tags, err := s.descriptor.Tags(); err == nil {
			for i := 0; i < tags.Len(); i++ {
				out.Tags = append(out.Tags, tags.At(i).Id())
			}
		}
	}
	return out
}

// shellPowerboxOfferDTOFromOffer formats the shared plain-Go offer as the
// bridge DTO. Tag ids are 16-digit lowercase hex with a 0x prefix.
func shellPowerboxOfferDTOFromOffer(o powerbox.Offer) shellPowerboxOfferDTO {
	tags := make([]string, 0, len(o.Tags))
	for _, id := range o.Tags {
		tags = append(tags, fmt.Sprintf("0x%016x", id))
	}
	return shellPowerboxOfferDTO{
		Token:       o.Token,
		GrainID:     o.GrainID,
		Title:       o.Title,
		VerbPhrase:  o.VerbPhrase,
		Description: o.Description,
		Tags:        tags,
	}
}

// shellPowerboxEventSink adapts the powerbox offer push to one SSE client's
// channel. The registry calls Offer from its own delivery goroutine; the HTTP
// handler is the only writer of the response body, so a full channel drops
// the push rather than blocking delivery to other shells.
type shellPowerboxEventSink struct {
	ch chan shellPowerboxOfferDTO
}

func (s *shellPowerboxEventSink) Offer(_ context.Context, p external.ServerEvents_offer) error {
	info, err := p.Args().Offer()
	if err != nil {
		return err
	}
	offer, err := powerbox.OfferFromInfo(info)
	if err != nil {
		return err
	}
	select {
	case s.ch <- shellPowerboxOfferDTOFromOffer(offer):
	default:
	}
	return nil
}

// handleShellEvents implements GET /shell/api/events: a Server-Sent Events
// stream of powerbox offers for the caller's account and user session.
func (s *server) handleShellEvents(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.log.Error("shell events: response writer cannot flush")
		s.writeJSONError(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}

	sink := &shellPowerboxEventSink{ch: make(chan shellPowerboxOfferDTO, shellEventStreamBuffer)}
	events := external.ServerEvents_ServerToClient(sink)
	subID := s.powerbox.subscribe(accountID, session.IDKey(sess.SessionID), events)
	defer s.powerbox.unsubscribe(subID)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ticker := time.NewTicker(shellEventKeepaliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-req.Context().Done():
			return
		case <-s.eventStreamsClosed:
			return
		case offer := <-sink.ch:
			data, err := json.Marshal(offer)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: offer\ndata: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// handleShellPendingOffers implements GET /shell/api/powerbox/offers: the
// catch-up listing of offers still waiting for this account and user session,
// oldest first.
func (s *server) handleShellPendingOffers(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	snapshots := s.powerbox.pendingOffers(accountID, session.IDKey(sess.SessionID))
	offers := make([]shellPowerboxOfferDTO, 0, len(snapshots))
	for _, snapshot := range snapshots {
		offers = append(offers, shellPowerboxOfferDTOFromOffer(shellPowerboxOfferFromSnapshot(snapshot)))
	}
	s.writeJSON(w, http.StatusOK, shellPendingOffersResponse{Offers: offers})
}

// handleShellAcceptOffer implements
// POST /shell/api/powerbox/offers/{token}/accept with body
// {"action":"add"|"open"|"save"|"dismiss"}. It runs resolveShellOffer, the
// same code ExternalApi.acceptOffer uses, so the token binding and capability
// release rules match; the registration is left in place on a wrong session.
func (s *server) handleShellAcceptOffer(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}
	token := mux.Vars(req)["token"]
	if token == "" {
		s.writeJSONError(w, http.StatusNotFound, ErrPowerboxTokenInvalid.Error())
		return
	}

	var payload shellAcceptOfferRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	id, err := resolveShellOffer(
		req.Context(), s, accountID, session.IDKey(sess.SessionID),
		token, payload.Action,
	)
	switch {
	case err == nil:
	case errors.Is(err, ErrPowerboxTokenInvalid):
		// The message is the existing invalid-token message; it names no
		// token and distinguishes no case.
		s.writeJSONError(w, http.StatusNotFound, ErrPowerboxTokenInvalid.Error())
		return
	case errors.Is(err, errPowerboxUnknownOfferAction):
		s.writeJSONError(w, http.StatusBadRequest, "unknown action")
		return
	default:
		s.log.Error("shell accept offer: resolving offer", "error", err)
		s.writeJSONError(w, http.StatusInternalServerError, "could not accept offer")
		return
	}

	if len(id) == 0 {
		s.writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	s.writeJSON(w, http.StatusOK, shellAcceptOfferResponse{
		ViewID: base64.RawURLEncoding.EncodeToString([]byte(id)),
	})
}

// handleShellPowerboxMatch implements POST /shell/api/powerbox/requests/match
// with body {"query":["<entry>",...]}. It decodes the app's opaque query
// entries server-side and returns the picker candidates: at most one platform
// network candidate plus one candidate per keyring grain whose cached
// matchRequests fulfil a query entry, sorted by title then grain id.
func (s *server) handleShellPowerboxMatch(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}

	var payload shellPowerboxMatchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	decoded, err := powerbox.DecodeQuery(payload.Query)
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "malformed query")
		return
	}
	candidates := []shellPowerboxCandidateDTO{}
	if len(decoded) > 0 {
		// One network candidate is enough even if several query entries
		// asked for it: the grant is a single approval of one host list.
		for i, data := range decoded {
			desc, err := powerbox.DecodeDescriptor(data)
			if err != nil {
				continue
			}
			if powerbox.WantsIpNetwork(desc) {
				candidates = append(candidates, shellPowerboxCandidateDTO{
					Network:    true,
					QueryIndex: i,
				})
				break
			}
		}

		tx, err := s.db.BeginTx(req.Context())
		if err != nil {
			s.log.Error("shell powerbox match: beginning transaction", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not match powerbox request")
			return
		}
		defer tx.Rollback()

		views, err := tx.AccountKeyring(accountID).AllUiViews()
		if err != nil {
			s.log.Error("shell powerbox match: listing keyring", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not match powerbox request")
			return
		}
		for _, view := range views {
			viewInfo, ok, err := tx.GrainViewInfo(view.Grain.ID)
			if err != nil {
				s.log.Error("shell powerbox match: reading cached view info",
					"grain", view.Grain.ID, "error", err)
				s.writeJSONError(w, http.StatusInternalServerError, "could not match powerbox request")
				return
			}
			if !ok || !viewInfo.IsValid() {
				continue
			}
			rawReqs, err := viewInfo.MatchRequests()
			if err != nil || !rawReqs.IsValid() || rawReqs.Len() == 0 {
				continue
			}
			// Re-encode the cached descriptors into standalone bytes.
			// A malformed cached entry is skipped rather than failing the
			// whole match (the old shell ignored per-grain decode errors).
			provisions := make([][]byte, 0, rawReqs.Len())
			for j := 0; j < rawReqs.Len(); j++ {
				raw, err := powerbox.EncodeDescriptor(rawReqs.At(j))
				if err != nil || len(raw) == 0 {
					continue
				}
				provisions = append(provisions, raw)
			}
			if len(provisions) == 0 {
				continue
			}
			for i := range decoded {
				matches, err := powerbox.MatchQuery([][]byte{decoded[i]}, provisions)
				if err != nil || !matches {
					continue
				}
				candidates = append(candidates, shellPowerboxCandidateDTO{
					GrainID:    string(view.Grain.ID),
					Title:      view.Grain.Title,
					QueryIndex: i,
				})
				break
			}
		}
		if err := tx.Commit(); err != nil {
			s.log.Error("shell powerbox match: committing", "error", err)
			s.writeJSONError(w, http.StatusInternalServerError, "could not match powerbox request")
			return
		}

		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].Title != candidates[j].Title {
				return candidates[i].Title < candidates[j].Title
			}
			return candidates[i].GrainID < candidates[j].GrainID
		})
	}
	s.writeJSON(w, http.StatusOK, shellPowerboxMatchResponse{Candidates: candidates})
}

// handleShellPowerboxBeginRequest implements
// POST /shell/api/powerbox/requests/begin with body
// {"requestingGrainId","pickedGrainId","query":[...],"queryIndex":N}. It
// decodes the query, takes the picked descriptor and runs the shared
// beginPowerboxRequestForGrain helper: the caller must have live access to
// both grains, the picked grain is started lazily, and the returned token is
// claimable only from the requesting grain's session.
func (s *server) handleShellPowerboxBeginRequest(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}

	var payload shellPowerboxBeginRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	decoded, err := powerbox.DecodeQuery(payload.Query)
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, errShellPowerboxBadQuery.Error())
		return
	}
	if payload.QueryIndex < 0 || payload.QueryIndex >= len(decoded) {
		s.writeJSONError(w, http.StatusBadRequest, "queryIndex is out of range")
		return
	}
	descriptor, err := powerbox.DecodeDescriptor(decoded[payload.QueryIndex])
	if err != nil {
		s.writeJSONError(w, http.StatusBadRequest, errPowerboxNoDescriptor.Error())
		return
	}

	token, err := beginPowerboxRequestForGrain(
		req.Context(), s, accountID, session.IDKey(sess.SessionID),
		types.GrainID(payload.RequestingGrainID),
		types.GrainID(payload.PickedGrainID),
		descriptor,
	)
	if err != nil {
		s.writeShellPowerboxRequestError(w, "begin powerbox request", err)
		return
	}
	s.writeJSON(w, http.StatusOK, shellPowerboxTokenResponse{Token: token})
}

// handleShellPowerboxNetworkRequest implements
// POST /shell/api/powerbox/requests/network with body
// {"requestingGrainId","hosts":[...]}. It runs the shared
// beginNetworkCapabilityRequestForGrain helper: host syntax, the caller's live
// access and the IP policy are checked at approval time, and the capability
// re-checks the policy on every call.
func (s *server) handleShellPowerboxNetworkRequest(w http.ResponseWriter, req *http.Request) {
	sess, accountID, ok := s.requireShellSession(w, req)
	if !ok {
		return
	}
	if !s.requireShellCSRF(w, req, sess) {
		return
	}

	var payload shellPowerboxNetworkRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10))
	if err := dec.Decode(&payload); err != nil {
		s.writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	token, err := beginNetworkCapabilityRequestForGrain(
		req.Context(), s, accountID, session.IDKey(sess.SessionID),
		types.GrainID(payload.RequestingGrainID), payload.Hosts,
	)
	if err != nil {
		s.writeShellPowerboxRequestError(w, "begin network request", err)
		return
	}
	s.writeJSON(w, http.StatusOK, shellPowerboxTokenResponse{Token: token})
}

// shellBridgeLogPath redacts the bearer token from a shell bridge request path
// before it is logged: /shell/api/powerbox/offers/{token}/accept names the
// token in the path, and offer/request tokens must never reach a log line.
func shellBridgeLogPath(path string) string {
	const prefix = "/shell/api/powerbox/offers/"
	if len(path) > len(prefix) && path[:len(prefix)] == prefix {
		rest := path[len(prefix):]
		for i := 0; i < len(rest); i++ {
			if rest[i] == '/' {
				return prefix + "{token}" + rest[i:]
			}
		}
	}
	return path
}
