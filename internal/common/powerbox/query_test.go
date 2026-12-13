package powerbox

import (
	"encoding/base64"
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "zenhack.net/go/tempest/capnp/powerbox"
)

// TestEncodeDecodeDescriptorRoundTrip checks that a descriptor copied out of
// its delivering message still matches after a round trip through bytes, which
// is how the shell keeps ViewInfo.matchRequests past the keyring sync.
func TestEncodeDecodeDescriptorRoundTrip(t *testing.T) {
	src := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 0x1234, value: textValue("file")},
		tagSpec{id: 0x5678},
	)
	data, err := EncodeDescriptor(src)
	require.NoError(t, err)
	require.NotEmpty(t, data)

	decoded, err := DecodeDescriptor(data)
	require.NoError(t, err)
	require.True(t, capnp.Struct(decoded).IsValid())

	query := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 0x1234, value: textValue("file")},
	)
	assert.True(t, DescriptorMatches(query, decoded),
		"a decoded copy must match what the original matched")
}

// TestEncodeDescriptorNull: a null descriptor encodes to nothing and decodes
// back to a null descriptor rather than an error. A grain that declares no
// matchRequests produces this.
func TestEncodeDescriptorNull(t *testing.T) {
	data, err := EncodeDescriptor(pb.PowerboxDescriptor{})
	require.NoError(t, err)
	assert.Empty(t, data)

	decoded, err := DecodeDescriptor(data)
	require.NoError(t, err)
	assert.False(t, capnp.Struct(decoded).IsValid())
}

// TestDecodeQueryEntry covers the `spk query` wire form: a packed descriptor,
// base64-encoded. Both the standard alphabet (what spk emits) and URL-safe
// base64 are accepted, with or without padding.
func TestDecodeQueryEntry(t *testing.T) {
	descriptor := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 0x1234, value: textValue("file")},
	)

	packed, err := capnp.Struct(descriptor).Message().MarshalPacked()
	require.NoError(t, err)

	encodings := map[string]*base64.Encoding{
		"std":       base64.StdEncoding,
		"std-nopad": base64.RawStdEncoding,
		"url":       base64.URLEncoding,
		"url-nopad": base64.RawURLEncoding,
	}
	for name, enc := range encodings {
		entry := enc.EncodeToString(packed)
		data, err := DecodeQueryEntry(entry)
		require.NoError(t, err, name)
		decoded, err := DecodeDescriptor(data)
		require.NoError(t, err, name)
		assert.True(t, DescriptorMatches(descriptor, decoded), name)
	}

	_, err = DecodeQueryEntry("not base64!!")
	assert.ErrorIs(t, err, ErrBadQuery)
}

// TestMatchQueryFiltersByMatchRequests is the filtering rule behind the
// picker: a grain is a candidate only when one of its matchRequests
// descriptors matches one of the app's query descriptors.
func TestMatchQueryFiltersByMatchRequests(t *testing.T) {
	invoices := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 0x1111, value: textValue("invoice")},
	)
	photos := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 0x1111, value: textValue("photo")},
	)
	query := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 0x1111, value: textValue("invoice")},
	)

	encoded := func(d pb.PowerboxDescriptor) []byte {
		t.Helper()
		data, err := EncodeDescriptor(d)
		require.NoError(t, err)
		return data
	}

	match, err := MatchQuery([][]byte{encoded(query)}, [][]byte{encoded(invoices)})
	require.NoError(t, err)
	assert.True(t, match, "query and matchRequests describe the same tag")

	match, err = MatchQuery([][]byte{encoded(query)}, [][]byte{encoded(photos)})
	require.NoError(t, err)
	assert.False(t, match, "a grain that only offers photos cannot fulfil an invoice request")

	// A grain with no matchRequests cannot fulfil anything.
	match, err = MatchQuery([][]byte{encoded(query)}, nil)
	require.NoError(t, err)
	assert.False(t, match)

	// A query list is a disjunction, matched against a provision list that is
	// also a disjunction.
	other := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 0x9999},
	)
	match, err = MatchQuery(
		[][]byte{encoded(other), encoded(query)},
		[][]byte{encoded(photos), encoded(invoices)},
	)
	require.NoError(t, err)
	assert.True(t, match, "one matching pair in the two lists is enough")
}

// TestGrainOriginMatching covers the shell's origin check: a message from
// https://evil is not accepted, and the reply origin is the iframe's exact
// origin.
func TestGrainOriginMatching(t *testing.T) {
	const root = "sandstorm.example.com"

	assert.Equal(t,
		"https://ui-abc123.sandstorm.example.com",
		GrainOrigin(root, true, "abc123"))

	sub, ok := OriginSubdomain("https://ui-abc123.sandstorm.example.com", root, true)
	require.True(t, ok)
	assert.Equal(t, "abc123", sub)

	for _, bad := range []string{
		"https://evil.example.com",
		"https://evil-sandstorm.example.com",
		"https://ui-abc123.evil.example.com",
		"http://ui-abc123.sandstorm.example.com", // wrong scheme
		"https://sandstorm.example.com",          // the shell's own origin
		"https://ui-.sandstorm.example.com",      // empty subdomain
		"https://ui-abc123.sandstorm.example.com/path",
	} {
		_, ok := OriginSubdomain(bad, root, true)
		assert.False(t, ok, "%q must not be accepted as a grain origin", bad)
	}
}
