package session

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGrainSealUnseal(t *testing.T) {
	cases := []GrainSession{
		{},
		{
			GrainID:   "RfLg3jgaJMXq4cqMpGonwL",
			SessionID: []byte("1234"),
		},
		{
			GrainID:   "RfLg3jgaJMXq4cqMpGonwL",
			SessionID: []byte("1234"),
			AccountID: "id_alice",
			TabID:     "dGhpcy1pcy1hLXRlc3QtdGFi",
		},
		{
			GrainID:   "RfLg3jgaJMXq4cqMpGonwL",
			SessionID: []byte("1234"),
			AccountID: "id_alice",
			ViewID:    "c2F2ZWQtdmlldy1pZA",
		},
	}
	for i, c := range cases {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			testGrainSealUnseal(t, c)
		})
	}
}

// TODO(cleanup): this is copypasta from testUserSealUnseal; factor out the common bits.
// this is a bit fiddly to do.
func testGrainSealUnseal(t *testing.T, sess GrainSession) {
	store := randomStore()
	data, err := sess.Seal(store)
	assert.NoError(t, err)
	var sessOut GrainSession

	assert.NoError(t, sessOut.Unseal(store, Payload{
		Data: data,
		// At some point, either this argument should just be the string,
		// or we should fail unsealing if this is wrong. For now it's
		// just ignored though:
		CookieName: "TODO",
	}))
	assert.Equal(t, sess, sessOut)
}

func TestGrainSealUnsealPowerboxPurpose(t *testing.T) {
	sess := GrainSession{
		GrainID:   "grain123",
		SessionID: []byte("1234"),
		AccountID: "id_alice",
		TabID:     "tab1",
		Powerbox: &PowerboxSession{
			Kind:              "request",
			RequestingGrainID: "grain456",
			QueryIndex:        2,
			OfferToken:        "tok",
			TabID:             "tab1",
			SessionID:         "provider-session-1",
		},
	}
	store := randomStore()
	data, err := sess.Seal(store)
	assert.NoError(t, err)
	var out GrainSession
	assert.NoError(t, out.Unseal(store, Payload{Data: data}))
	assert.Equal(t, sess, out)
}
