package session

import (
	"zenhack.net/go/tempest/internal/capnp/cookie"
	"zenhack.net/go/tempest/internal/common/types"
)

// PowerboxSession is the purpose of a grain session minted for an embedded
// powerbox provider iframe (M17-12). It is copied out of cookie.PowerboxSession
// by pogs; an ordinary grain session leaves GrainSession.Powerbox nil.
type PowerboxSession struct {
	Kind              string `capnp:"kind"`
	RequestingGrainID string `capnp:"requestingGrainId"`
	QueryIndex        uint32 `capnp:"queryIndex"`
	OfferToken        string `capnp:"offerToken"`
	TabID             string `capnp:"tabId"`
	SessionID         string `capnp:"sessionId"`
}

type GrainSession struct {
	GrainID   types.GrainID    `capnp:"grainId"`
	SessionID []byte           `capnp:"sessionId"`
	AccountID string           `capnp:"accountId"`
	TabID     string           `capnp:"tabId"`
	Powerbox  *PowerboxSession `capnp:"powerbox"`
	ViewID    string           `capnp:"viewId"`
}

func (sess *GrainSession) Unseal(store Store, payload Payload) error {
	return unseal(sess, cookie.GrainSession_TypeID, store, payload)
}

func (sess GrainSession) Seal(store Store) (string, error) {
	return seal(
		sess,
		cookie.GrainSession_TypeID,
		cookie.NewRootGrainSession,
		store,
	)
}

func (sess GrainSession) CookieName() string {
	return "sandstorm-grain-session"
}
