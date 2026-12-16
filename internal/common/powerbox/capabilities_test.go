package powerbox

import (
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apisession "zenhack.net/go/tempest/capnp/api-session"
	pb "zenhack.net/go/tempest/capnp/powerbox"
)

func apiSessionTagValue(url, auth string, scopes ...string) func(*testing.T, *capnp.Segment) capnp.Ptr {
	return func(t *testing.T, seg *capnp.Segment) capnp.Ptr {
		t.Helper()
		tag, err := apisession.NewApiSession_PowerboxTag(seg)
		require.NoError(t, err)
		require.NoError(t, tag.SetCanonicalUrl(url))
		require.NoError(t, tag.SetAuthentication(auth))
		list, err := tag.NewOauthScopes(int32(len(scopes)))
		require.NoError(t, err)
		for i, s := range scopes {
			require.NoError(t, list.At(i).SetName(s))
		}
		return tag.ToPtr()
	}
}

func TestOfferedFromDescriptorsDecodesTags(t *testing.T) {
	preferred := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_preferred,
		tagSpec{id: apisession.ApiSession_TypeID, value: apiSessionTagValue("https://api.example", "basic", "read", "write")},
		tagSpec{id: IpNetworkTypeID},
	)
	unknownPayload := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 0x1234, value: textValue("opaque")},
	)
	unreadable := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: apisession.ApiSession_TypeID, value: textValue("not a struct")},
	)
	skipped := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_unacceptable,
		tagSpec{id: IpNetworkTypeID},
	)

	_, seg := capnp.NewSingleSegmentMessage(nil)
	list, err := pb.NewPowerboxDescriptor_List(seg, 4)
	require.NoError(t, err)
	for i, d := range []pb.PowerboxDescriptor{preferred, unknownPayload, unreadable, skipped} {
		require.NoError(t, capnp.Struct(list.At(i)).CopyFrom(capnp.Struct(d)))
	}

	offered := OfferedFromDescriptors(list)
	require.Len(t, offered, 3, "unacceptable descriptors are omitted")

	first := offered[0]
	assert.Equal(t, "preferred", first.Quality)
	require.Len(t, first.Tags, 2)
	assert.Equal(t, "ApiSession", first.Tags[0].InterfaceName)
	assert.Equal(t, "https://api.example", first.Tags[0].CanonicalURL)
	assert.Equal(t, "basic", first.Tags[0].Authentication)
	assert.True(t, first.Tags[0].OAuthRequired)
	assert.Equal(t, []string{"read", "write"}, first.Tags[0].OAuthScopes)
	assert.False(t, first.Tags[0].Unreadable)
	assert.Equal(t, "IpNetwork", first.Tags[1].InterfaceName)
	assert.False(t, first.Tags[1].Unreadable)

	second := offered[1]
	require.Len(t, second.Tags, 1)
	assert.Empty(t, second.Tags[0].InterfaceName)
	assert.True(t, second.Tags[0].Unreadable,
		"an opaque value on a non-ApiSession tag is marked unreadable")

	third := offered[2]
	require.Len(t, third.Tags, 1)
	assert.True(t, third.Tags[0].Unreadable,
		"a non-struct ApiSession value is marked unreadable")

	// An invalid/null list yields nothing rather than panicking.
	assert.Empty(t, OfferedFromDescriptors(pb.PowerboxDescriptor_List{}))
}
