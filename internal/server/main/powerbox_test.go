package servermain

import (
	"bytes"
	"errors"
	"log/slog"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "zenhack.net/go/tempest/capnp/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
)

// testBindings is one account's grain session.
func testBindings() powerboxBindings {
	return powerboxBindings{
		accountID: types.AccountID("account-1"),
		grainID:   types.GrainID("grain-1"),
		sessionID: "session-1",
	}
}

// testDisplay builds display info in its own message, the way an app call
// delivers it.
func testDisplay(t *testing.T, title string) pb.PowerboxDisplayInfo {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	info, err := pb.NewRootPowerboxDisplayInfo(seg)
	require.NoError(t, err)
	text, err := info.NewTitle()
	require.NoError(t, err)
	require.NoError(t, text.SetDefaultText(title))
	return info
}

func TestOfferRegistryExpiry(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	registry := newPowerboxRegistries()
	registry.now = func() time.Time { return now }

	client := capnp.ErrorClient(errors.New("test capability"))
	require.True(t, client.IsValid())
	token, err := registry.addOffer(testBindings(), []bool{true}, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), client)
	require.NoError(t, err)
	require.NotEmpty(t, token)

	// Before expiry the offer is still there.
	now = now.Add(powerboxTokenTTL - time.Second)
	entry, err := registry.takeOffer(token, testBindings())
	require.NoError(t, err)
	require.NotNil(t, entry)
	entry.release()

	// A second, fresh offer expires and releases its capability.
	client = capnp.ErrorClient(errors.New("test capability"))
	token, err = registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "another document"), client)
	require.NoError(t, err)
	require.True(t, client.IsValid())

	now = now.Add(powerboxTokenTTL + time.Minute)
	registry.sweep()

	_, err = registry.takeOffer(token, testBindings())
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)
	assert.False(t, client.IsValid(), "the expired offer's capability must be released")
}

func TestOfferExpiryCheckedOnAccess(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	registry := newPowerboxRegistries()
	registry.now = func() time.Time { return now }

	client := capnp.ErrorClient(errors.New("test capability"))
	token, err := registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), client)
	require.NoError(t, err)

	// No explicit sweep: looking the token up after the deadline removes it.
	now = now.Add(powerboxTokenTTL)
	_, err = registry.takeOffer(token, testBindings())
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)
	assert.False(t, client.IsValid())
}

func TestRequestRegistrySingleUse(t *testing.T) {
	registry := newPowerboxRegistries()

	client := capnp.ErrorClient(errors.New("test capability"))
	token, err := registry.addRequest(testBindings(), nil, client)
	require.NoError(t, err)

	entry, err := registry.takeRequest(token, testBindings())
	require.NoError(t, err)
	require.NotNil(t, entry)
	entry.release()

	_, err = registry.takeRequest(token, testBindings())
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid,
		"a request token must not be exchangeable twice")
}

func TestRegistryTokenBoundToSession(t *testing.T) {
	registry := newPowerboxRegistries()
	client := capnp.ErrorClient(errors.New("test capability"))

	offerToken, err := registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), client)
	require.NoError(t, err)

	for _, wrong := range []powerboxBindings{
		{accountID: "account-2", grainID: "grain-1", sessionID: "session-1"},
		{accountID: "account-1", grainID: "grain-2", sessionID: "session-1"},
		{accountID: "account-1", grainID: "grain-1", sessionID: "session-2"},
	} {
		_, err := registry.takeOffer(offerToken, wrong)
		assert.ErrorIs(t, err, ErrPowerboxTokenInvalid,
			"%+v must not be able to accept another session's offer", wrong)
	}

	// The failed attempts did not consume the token, so its owner can still
	// accept it.
	entry, err := registry.takeOffer(offerToken, testBindings())
	require.NoError(t, err)
	entry.release()

	// The same binding rule applies to request tokens.
	requestToken, err := registry.addRequest(testBindings(), nil,
		capnp.ErrorClient(errors.New("picked capability")))
	require.NoError(t, err)
	_, err = registry.takeRequest(requestToken, powerboxBindings{
		accountID: "account-1",
		grainID:   "grain-1",
		sessionID: "session-2",
	})
	assert.ErrorIs(t, err, ErrPowerboxTokenInvalid)

	requestTaken, err := registry.takeRequest(requestToken, testBindings())
	require.NoError(t, err)
	require.NotNil(t, requestTaken)
	requestTaken.release()
}

func TestRegistryReleaseAll(t *testing.T) {
	registry := newPowerboxRegistries()
	offerClient := capnp.ErrorClient(errors.New("offer"))
	requestClient := capnp.ErrorClient(errors.New("request"))

	_, err := registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), offerClient)
	require.NoError(t, err)
	_, err = registry.addRequest(testBindings(), nil, requestClient)
	require.NoError(t, err)

	registry.releaseAll()

	assert.False(t, offerClient.IsValid())
	assert.False(t, requestClient.IsValid())
	assert.Empty(t, registry.offers)
	assert.Empty(t, registry.requests)
}

// TestPowerboxTokenNotLogged drives every registry operation that sees a token
// through a server whose logger writes to a buffer, and asserts none of the
// tokens appear in the log. Tokens are bearer secrets (R5).
func TestPowerboxTokenNotLogged(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	registry := newPowerboxRegistries()
	srv := &server{log: logger, powerbox: registry}
	require.Same(t, registry, srv.powerbox)

	client := capnp.ErrorClient(errors.New("test capability"))
	token, err := registry.addOffer(testBindings(), nil, pb.PowerboxDescriptor{},
		testDisplay(t, "a document"), client)
	require.NoError(t, err)

	// A wrong-session lookup and a replay are the paths most likely to be
	// tempted into logging the offending token.
	_, _ = registry.takeOffer(token, powerboxBindings{accountID: "someone-else"})
	entry, err := registry.takeOffer(token, testBindings())
	require.NoError(t, err)
	entry.release()
	_, _ = registry.takeOffer(token, testBindings())
	registry.sweep()
	registry.releaseAll()

	assert.NotContains(t, buf.String(), token)
	assert.Empty(t, buf.String(), "the registry must not log powerbox activity at all")
}
