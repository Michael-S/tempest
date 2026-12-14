package browsermain

import (
	"context"
	"errors"
	"sort"
	"syscall/js"

	"capnproto.org/go/capnp/v3"
	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
)

// PowerboxRequestState is the shell's copy of an app's outstanding powerbox
// request (M4-04c): who asked, where to reply, what they asked for, and which
// of the user's grains can answer.
//
// Source, RpcID and Origin are kept as JavaScript values because the reply is
// a postMessage to the requesting iframe. The reply is always sent to Origin,
// the exact origin the message event reported, which the caller has already
// checked against the iframe's grain origin (powerbox.OriginSubdomain).
type PowerboxRequestState struct {
	// GrainID is the grain whose iframe sent the request.
	GrainID types.GrainID

	// Origin is that iframe's exact origin, the only targetOrigin the reply
	// may use. Never "*": the reply carries a bearer token.
	Origin string

	// Source is event.source, the requesting iframe's window.
	Source js.Value

	// RpcID is the app's own correlation id, echoed back in the reply. It is
	// an opaque JSON value (usually a string).
	RpcID js.Value

	// SaveLabel is the app's suggested petname for the picked capability.
	// Release 1 does not persist the grant, so it is accepted and unused.
	SaveLabel string

	// Query is each posted query descriptor as standalone encoded bytes.
	Query [][]byte

	// Candidates are the keyring grains that can fulfil the query, sorted by
	// title. Empty means nothing the user holds matches; the dialog then
	// explains that and offers only Cancel. A candidate with Network set is
	// the platform's own IP network capability (M4-09b), not a grain.
	Candidates []PowerboxCandidate

	// Hosts is what the user has typed into the network candidate's host
	// field: the destinations the grant will allow. It is empty until the user
	// types, and is only used when a Network candidate is offered.
	Hosts string

	// Error is a user-facing explanation shown in the dialog instead of the
	// candidate list (e.g. a malformed query).
	Error string
}

// PowerboxCandidate is one thing that can answer the request, with the index
// of the query descriptor it matched. That descriptor is what the server
// records as the "query the pick matched".
type PowerboxCandidate struct {
	// GrainID is the keyring grain that can answer the request. Empty when
	// Network is set: the platform serves that capability itself.
	GrainID types.GrainID

	Title string

	// Network marks the platform's own `IpNetwork` capability (M4-09b). It is
	// the only candidate source that is not a grain, and the only one that
	// asks the user for a host allowlist.
	Network bool

	QueryIndex int
}

// powerboxListenerFunc keeps the window message listener alive. js.FuncOf's
// documentation requires the caller to hold a reference: without one the
// callback can be garbage-collected and the browser then calls freed memory.
var powerboxListenerFunc js.Func

// powerboxMessageListener registers (and returns) the window `message`
// listener that forwards events into the tea loop. Every event is forwarded;
// the model decides whether it is a powerbox request from one of our iframes.
func powerboxMessageListener(send func(Msg)) js.Func {
	powerboxListenerFunc = js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) > 0 {
			send(PowerboxMessageEvent{Event: args[0]})
		}
		return nil
	})
	return powerboxListenerFunc
}

// PowerboxMessageEvent wraps a window `message` event. The listener runs
// outside the tea loop, so it forwards the raw event and the model does the
// validation: only the model knows the grain subdomains and the shell's root
// host.
type PowerboxMessageEvent struct {
	Event js.Value
}

// PowerboxRequestReceived is a validated `powerboxRequest` postMessage from
// one of the grain iframes. It carries no capnp structs: the query is already
// decoded to standalone byte slices.
type PowerboxRequestReceived struct {
	GrainID   types.GrainID
	Origin    string
	Source    js.Value
	RpcID     js.Value
	Query     [][]byte
	SaveLabel string
}

// PowerboxSelectRequest is the user clicking one candidate in the picker.
type PowerboxSelectRequest struct {
	GrainID types.GrainID
}

// PowerboxCancelRequest dismisses the picker without picking anything; the
// requesting app gets an error reply so it is not left waiting.
type PowerboxCancelRequest struct{}

// EditPowerboxHosts records what the user typed into the network candidate's
// host field (M4-09b). The value is validated by the server, not here.
type EditPowerboxHosts struct {
	NewValue string
}

// PowerboxGrantNetworkRequest is the user approving the typed host list for the
// platform's IP network capability. The server mints the token the app claims;
// the grant reaches only the hosts in that list.
type PowerboxGrantNetworkRequest struct{}

// PowerboxRequestSent reports the outcome of beginPowerboxRequest. The
// registration itself is what the app redeems, so a success needs nothing on
// screen; a failure is shown as an ordinary error.
type PowerboxRequestSent struct {
	Err error
}

func (msg PowerboxMessageEvent) Update(m *Model) Cmd {
	req, ok := m.powerboxRequestFromEvent(msg.Event)
	if !ok {
		// Not a powerbox request, or not from one of our grain iframes. Do
		// not answer: an unrecognized sender must not learn anything.
		return nil
	}
	return req.Update(m)
}

// powerboxRequestFromEvent validates a message event and extracts the request.
// Two checks decide acceptance:
//
//  1. event.origin must be exactly `scheme://ui-<subdomain>.<root>` for a
//     grain the shell knows. This is the security check (R1); event.data is
//     whatever the sender chose to send.
//  2. event.data.powerboxRequest must be present.
func (m Model) powerboxRequestFromEvent(event js.Value) (PowerboxRequestReceived, bool) {
	var zero PowerboxRequestReceived
	data := event.Get("data")
	if data.Type() != js.TypeObject {
		return zero, false
	}
	request := data.Get("powerboxRequest")
	if request.Type() != js.TypeObject {
		return zero, false
	}
	origin := event.Get("origin").String()
	subdomain, ok := powerbox.OriginSubdomain(origin, m.ServerAddr.Host, m.ServerAddr.TLS)
	if !ok {
		return zero, false
	}
	grainID, ok := m.grainIDForSubdomain(subdomain)
	if !ok {
		return zero, false
	}
	source := event.Get("source")
	if source.Type() != js.TypeObject {
		return zero, false
	}
	rpcID := request.Get("rpcId")
	if rpcID.Type() != js.TypeString && rpcID.Type() != js.TypeNumber {
		return zero, false
	}

	req := PowerboxRequestReceived{
		GrainID: grainID,
		Origin:  origin,
		Source:  source,
		RpcID:   rpcID,
	}
	if label := request.Get("saveLabel"); label.Type() == js.TypeObject {
		if text := label.Get("defaultText"); text.Type() == js.TypeString {
			req.SaveLabel = text.String()
		}
	}

	query := request.Get("query")
	if query.Type() == js.TypeObject {
		entries := make([]string, 0, query.Length())
		for i := 0; i < query.Length(); i++ {
			entry := query.Index(i)
			if entry.Type() != js.TypeString {
				return zero, false
			}
			entries = append(entries, entry.String())
		}
		decoded, err := powerbox.DecodeQuery(entries)
		if err != nil {
			// The query is malformed. Answering with an error is better
			// than silence: the app is waiting for a reply.
			req.Query = nil
			postPowerboxError(req.Source, req.Origin, req.RpcID, "the app sent a malformed powerbox query")
			return zero, false
		}
		req.Query = decoded
	}
	return req, true
}

// grainIDForSubdomain maps an iframe's subdomain back to a keyring entry.
func (m Model) grainIDForSubdomain(subdomain string) (types.GrainID, bool) {
	for id, grain := range m.Grains {
		if grain.Subdomain == subdomain {
			return id, true
		}
	}
	return "", false
}

// Update shows the picker for a validated request.
func (msg PowerboxRequestReceived) Update(m *Model) Cmd {
	if len(msg.Query) == 0 {
		postPowerboxError(msg.Source, msg.Origin, msg.RpcID, "the app did not say what kind of capability it is looking for")
		return nil
	}
	if m.PowerboxRequest != nil {
		// One request on screen at a time. Refuse the second one with a
		// reply so its app does not hang waiting for the token.
		postPowerboxError(msg.Source, msg.Origin, msg.RpcID, "another app is already asking for a capability; finish that request first")
		return nil
	}
	state := PowerboxRequestState{
		GrainID:   msg.GrainID,
		Origin:    msg.Origin,
		Source:    msg.Source,
		RpcID:     msg.RpcID,
		Query:     msg.Query,
		SaveLabel: msg.SaveLabel,
	}
	state.Candidates = m.matchPowerboxCandidates(msg.Query)
	m.PowerboxRequest = &state
	return nil
}

// matchPowerboxCandidates lists what can fulfil one of the posted query
// descriptors, from two sources (M4-04c, M4-09b):
//
//  1. the platform's own IP network capability, when the app asked for an
//     `IpNetwork` (the one candidate source that is not a grain, and the only
//     way an app can get outbound network access);
//  2. the keyring grains whose ViewInfo.matchRequests can fulfil the query. A
//     grain with no matchRequests cannot fulfil anything; identity requests
//     have no candidate source in release 1, so an app asking for one sees the
//     "nothing matches" message.
func (m Model) matchPowerboxCandidates(query [][]byte) []PowerboxCandidate {
	var out []PowerboxCandidate

	// One network candidate is enough even if several query entries asked for
	// it: the grant is a single approval of a single host list.
	for i := range query {
		desc, err := powerbox.DecodeDescriptor(query[i])
		if err != nil {
			continue
		}
		if powerbox.WantsIpNetwork(desc) {
			// No Title: the dialog names it with a localized string, since
			// it is the platform's capability rather than a user-named grain.
			out = append(out, PowerboxCandidate{Network: true, QueryIndex: i})
			break
		}
	}

	for id, grain := range m.Grains {
		if len(grain.ViewInfo.MatchRequests) == 0 {
			continue
		}
		for i := range query {
			matches, err := powerbox.MatchQuery(
				[][]byte{query[i]}, grain.ViewInfo.MatchRequests,
			)
			if err != nil || !matches {
				continue
			}
			out = append(out, PowerboxCandidate{
				GrainID:    id,
				Title:      grain.Title,
				QueryIndex: i,
			})
			break
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Title != out[j].Title {
			return out[i].Title < out[j].Title
		}
		return out[i].GrainID < out[j].GrainID
	})
	return out
}

// Update sends the pick to the server, which mints the token the app claims.
func (msg PowerboxSelectRequest) Update(m *Model) Cmd {
	req := m.PowerboxRequest
	if req == nil {
		return nil
	}
	var candidate *PowerboxCandidate
	for i := range req.Candidates {
		if req.Candidates[i].Network {
			// The network candidate is granted with
			// PowerboxGrantNetworkRequest, not by picking a grain.
			continue
		}
		if req.Candidates[i].GrainID == msg.GrainID {
			candidate = &req.Candidates[i]
			break
		}
	}
	if candidate == nil {
		return nil
	}
	grain, ok := m.Grains[msg.GrainID]
	if !ok || !capnp.Client(grain.Controller).IsValid() {
		postPowerboxError(req.Source, req.Origin, req.RpcID, "that grain is no longer available")
		m.PowerboxRequest = nil
		return nil
	}

	// Take everything the async call needs off the model now: the model may
	// change while the RPC is in flight.
	api := m.API.AddRef()
	controller := grain.Controller.AddRef()
	descriptor := req.Query[candidate.QueryIndex]
	requestingGrain := req.GrainID
	source, origin, rpcID := req.Source, req.Origin, req.RpcID
	m.PowerboxRequest = nil

	return func(ctx context.Context, sendMsg func(Msg)) {
		defer api.Release()
		defer controller.Release()

		desc, err := powerbox.DecodeDescriptor(descriptor)
		if err != nil {
			postPowerboxError(source, origin, rpcID, "internal error preparing the request")
			return
		}
		fut, rel := api.BeginPowerboxRequest(ctx, func(p external.ExternalApi_beginPowerboxRequest_Params) error {
			if err := p.SetCap(capnp.Client(controller.AddRef())); err != nil {
				return err
			}
			if err := p.SetDescriptor(desc); err != nil {
				return err
			}
			return p.SetGrainId(string(requestingGrain))
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			postPowerboxError(source, origin, rpcID, err.Error())
			sendMsg(PowerboxRequestSent{Err: err})
			return
		}
		token, err := res.Token()
		if err != nil {
			postPowerboxError(source, origin, rpcID, "internal error minting the request token")
			sendMsg(PowerboxRequestSent{Err: err})
			return
		}
		postPowerboxToken(source, origin, rpcID, token)
		sendMsg(PowerboxRequestSent{})
	}
}

// Update records the host field of the network candidate (M4-09b).
func (msg EditPowerboxHosts) Update(m *Model) Cmd {
	if m.PowerboxRequest == nil {
		return nil
	}
	m.PowerboxRequest.Hosts = msg.NewValue
	return nil
}

// Update sends the approved host list to the server, which mints the token the
// app claims. Nothing is sent when the field is empty: an unrestricted network
// capability is never granted, and the dialog says so rather than calling the
// server to be refused.
func (msg PowerboxGrantNetworkRequest) Update(m *Model) Cmd {
	req := m.PowerboxRequest
	if req == nil {
		return nil
	}
	hosts := powerbox.ParseHostList(req.Hosts)
	if len(hosts) == 0 {
		m.Errors = append(m.Errors, errPowerboxNoHosts)
		return nil
	}

	// Take everything the async call needs off the model now: the model may
	// change while the RPC is in flight.
	api := m.API.AddRef()
	requestingGrain := req.GrainID
	source, origin, rpcID := req.Source, req.Origin, req.RpcID
	m.PowerboxRequest = nil

	return func(ctx context.Context, sendMsg func(Msg)) {
		defer api.Release()

		fut, rel := api.BeginNetworkCapabilityRequest(ctx, func(p external.ExternalApi_beginNetworkCapabilityRequest_Params) error {
			if err := p.SetGrainId(string(requestingGrain)); err != nil {
				return err
			}
			list, err := p.NewHosts(int32(len(hosts)))
			if err != nil {
				return err
			}
			for i, host := range hosts {
				if err := list.Set(i, host); err != nil {
					return err
				}
			}
			return nil
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			postPowerboxError(source, origin, rpcID, err.Error())
			sendMsg(PowerboxRequestSent{Err: err})
			return
		}
		token, err := res.Token()
		if err != nil {
			postPowerboxError(source, origin, rpcID, "internal error minting the request token")
			sendMsg(PowerboxRequestSent{Err: err})
			return
		}
		postPowerboxToken(source, origin, rpcID, token)
		sendMsg(PowerboxRequestSent{})
	}
}

// Update dismisses the picker and tells the app it was cancelled.
func (msg PowerboxCancelRequest) Update(m *Model) Cmd {
	req := m.PowerboxRequest
	if req == nil {
		return nil
	}
	m.PowerboxRequest = nil
	postPowerboxError(req.Source, req.Origin, req.RpcID, "the user cancelled the request")
	return nil
}

// Update surfaces a failed beginPowerboxRequest. The app has already been
// told; this is for the shell's own error list.
func (msg PowerboxRequestSent) Update(m *Model) Cmd {
	if msg.Err != nil {
		m.Errors = append(m.Errors, msg.Err)
	}
	return nil
}

// postPowerboxToken sends the reply sandstorm-http-bridge apps expect:
// `{rpcId, token}` posted to the iframe's exact origin. The token is a bearer
// secret and is never logged or rendered.
func postPowerboxToken(source js.Value, origin string, rpcID js.Value, token string) {
	reply := js.Global().Get("Object").New()
	reply.Set("rpcId", rpcID)
	reply.Set("token", token)
	source.Call("postMessage", reply, origin)
}

// postPowerboxError sends `{rpcId, error}` to the requesting iframe, the
// failure shape the postMessage protocol documents.
func postPowerboxError(source js.Value, origin string, rpcID js.Value, message string) {
	reply := js.Global().Get("Object").New()
	reply.Set("rpcId", rpcID)
	reply.Set("error", message)
	source.Call("postMessage", reply, origin)
}

// errPowerboxNoCandidates is the message the picker shows when nothing the
// user holds matches. Identity capabilities are not a candidate source in
// release 1 (R2), which is the common reason an app sees this.
var errPowerboxNoCandidates = errors.New(
	"no capability of yours matches this request; identity requests are not supported yet",
)

// errPowerboxNoHosts is shown when the user presses Grant without naming a
// host. An unrestricted IpNetwork is never granted (M4-09b R3), so there is
// nothing to send.
var errPowerboxNoHosts = errors.New(
	"type at least one host (separated by commas or spaces) before granting network access",
)
