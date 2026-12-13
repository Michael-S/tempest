package browsermain

import (
	"context"

	"zenhack.net/go/tempest/capnp/external"
	"zenhack.net/go/tempest/internal/common/powerbox"
)

// eventSink is the ServerEvents capability the shell hands to the server with
// ExternalApi.events (M4-04b). The server calls Offer from the capnp RPC
// goroutine; the call is forwarded into the tea loop, which owns the model.
//
// The sink is per connection. A reload creates a new one, and the old
// subscription dies with its connection; loadPendingOffers is what closes the
// gap between the two.
type eventSink struct {
	send func(Msg)
}

func (s eventSink) Offer(_ context.Context, p external.ServerEvents_offer) error {
	info, err := p.Args().Offer()
	if err != nil {
		return err
	}
	offer, err := powerbox.OfferFromInfo(info)
	if err != nil {
		return err
	}
	s.send(OfferReceived{Offer: offer})
	return nil
}

// subscribeEvents hands the server this connection's event sink. A failure is
// reported but never fatal: offers are still fetchable with pendingOffers,
// which loadPendingOffers does right after this.
func subscribeEvents(ctx context.Context, api external.ExternalApi, sink external.ServerEvents) error {
	fut, rel := api.Events(ctx, func(p external.ExternalApi_events_Params) error {
		return p.SetEvents(sink)
	})
	defer rel()
	_, err := fut.Struct()
	return err
}

// loadPendingOffers fetches the offers registered while no shell was subscribed
// (before this tab opened, or while it was reloading) and sends them to the
// app as OffersLoaded. A malformed entry is skipped rather than failing the
// whole list: the rest of the offers are still valid.
func loadPendingOffers(ctx context.Context, api external.ExternalApi, send func(Msg)) {
	fut, rel := api.PendingOffers(ctx, nil)
	defer rel()
	res, err := fut.Struct()
	if err != nil {
		send(NewError{Err: err})
		return
	}
	list, err := res.Offers()
	if err != nil {
		send(NewError{Err: err})
		return
	}
	offers := make([]powerbox.Offer, 0, list.Len())
	for i := 0; i < list.Len(); i++ {
		offer, err := powerbox.OfferFromInfo(list.At(i))
		if err != nil {
			continue
		}
		offers = append(offers, offer)
	}
	send(OffersLoaded{Offers: offers})
}
