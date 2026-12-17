package browsermain

// This file contains message types and Update handlers for messages_powerbox.go.
// A Msg type and its Update method live together in one domain file; message.go keeps the core wiring.

import (
	"context"

	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/powerbox"
)

// OfferReceived is a powerbox offer the server pushed over ServerEvents
// (M4-04b). Offer carries no capnp pointers, so it survives the RPC message.
type OfferReceived struct {
	Offer powerbox.Offer
}

// OffersLoaded is the result of the pendingOffers fetch done on page load: the
// offers registered while no shell was subscribed. It is merged with anything
// already pushed, by token, so a reload-induced double delivery shows one
// dialog.
type OffersLoaded struct {
	Offers []powerbox.Offer
}

// AcceptOffer asks the server to resolve an offer dialog. Action is one of
// "add", "open", "save" or "dismiss"; GrainID is the offering grain, which the
// shell needs for "open" (the server re-derives it from the registration).
type AcceptOffer struct {
	Token   string
	GrainID string
	Action  string
}

// OfferResolved reports the outcome of AcceptOffer. The dialog entry is removed
// either way: an expired or refused token must not stay on screen, because
// clicking it again can only fail.
type OfferResolved struct {
	Token   string
	GrainID string
	Action  string
	ViewID  string
	Err     error
}

// OfferReceived queues a pushed powerbox offer (M4-04b). It is folded into
// OffersLoaded so the push and fetch paths share one merge rule: a push and a
// pendingOffers result can race after a reload, and the token decides.
func (msg OfferReceived) Update(m *Model) Cmd {
	return OffersLoaded{Offers: []powerbox.Offer{msg.Offer}}.Update(m)
}

// OffersLoaded merges offers fetched on page load into the queue. Duplicates
// (same token) are dropped; the server's order is kept.
func (msg OffersLoaded) Update(m *Model) Cmd {
	known := make(map[string]bool, len(m.Offers))
	for _, offer := range m.Offers {
		known[offer.Token] = true
	}
	for _, offer := range msg.Offers {
		if known[offer.Token] {
			continue
		}
		known[offer.Token] = true
		m.Offers = append(m.Offers, offer)
	}
	return nil
}

// AcceptOffer sends the user's choice for one offer to the server. The RPC runs
// off the model so the dialog stays responsive; OfferResolved removes the entry
// when the outcome arrives, success or failure.
func (msg AcceptOffer) Update(m *Model) Cmd {
	queued := false
	for _, offer := range m.Offers {
		if offer.Token == msg.Token {
			queued = true
			break
		}
	}
	if !queued {
		// Already resolved (a double click, or the queue moved on).
		return nil
	}

	api := m.API.AddRef()
	return func(ctx context.Context, sendMsg func(Msg)) {
		defer api.Release()
		fut, rel := api.AcceptOffer(ctx, func(p external.ExternalApi_acceptOffer_Params) error {
			if err := p.SetToken(msg.Token); err != nil {
				return err
			}
			return p.SetAction(msg.Action)
		})
		defer rel()
		res, err := fut.Struct()
		if err != nil {
			sendMsg(OfferResolved{Token: msg.Token, GrainID: msg.GrainID, Action: msg.Action, Err: err})
			return
		}
		id, err := res.ViewId()
		if err != nil {
			sendMsg(OfferResolved{Token: msg.Token, GrainID: msg.GrainID, Action: msg.Action, Err: err})
			return
		}
		// ViewId points into the results message; copy it out before rel().
		sendMsg(OfferResolved{
			Token:   msg.Token,
			GrainID: msg.GrainID,
			Action:  msg.Action,
			ViewID:  string(append([]byte(nil), id...)),
		})
	}
}

// OfferResolved drops the resolved offer from the queue and reflects the
// outcome. "add" and "save" add a keyring entry, so the grain list is resynced;
// "open" also navigates to the offering grain, which is the only destination
// the shell can render (the grain list shows one row per grain, M4-02b).
func (msg OfferResolved) Update(m *Model) Cmd {
	remaining := m.Offers[:0]
	for _, offer := range m.Offers {
		if offer.Token != msg.Token {
			remaining = append(remaining, offer)
		}
	}
	m.Offers = remaining

	if msg.Err != nil {
		return NewError{Err: msg.Err}.Update(m)
	}
	switch msg.Action {
	case "add", "save":
		return ResyncGrains{}.Update(m)
	case "open":
		grainID := msg.GrainID
		return func(_ context.Context, _ func(Msg)) {
			if grainID != "" {
				navigate("#/grain/" + grainID)
			}
		}
	}
	return nil
}
