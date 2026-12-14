package powerbox

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "zenhack.net/go/tempest/capnp/powerbox"
)

func TestWantsIpNetwork(t *testing.T) {
	cases := []struct {
		name string
		tags []tagSpec
		want bool
	}{
		{
			name: "the interface tag alone",
			tags: []tagSpec{{id: IpNetworkTypeID}},
			want: true,
		},
		{
			name: "with a null tag value",
			tags: []tagSpec{{id: IpNetworkTypeID, value: nullValue}},
			want: true,
		},
		{
			name: "a text metadata value is still the interface request",
			tags: []tagSpec{{id: IpNetworkTypeID, value: textValue("host.example")}},
			want: true,
		},
		{
			name: "another capability type",
			tags: []tagSpec{{id: 0x1234}},
			want: false,
		},
		{
			name: "network plus another constraint",
			tags: []tagSpec{{id: IpNetworkTypeID}, {id: 0x1234}},
			want: false,
		},
		{
			name: "no tags",
			tags: nil,
			want: false,
		},
	}
	for _, tc := range cases {
		desc := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable, tc.tags...)
		assert.Equal(t, tc.want, WantsIpNetwork(desc), tc.name)
	}

	// A malformed descriptor asks for nothing.
	assert.False(t, WantsIpNetwork(pb.PowerboxDescriptor{}))
}

// TestIpNetworkTagSurvivesTheWire covers the shell's path: it decodes the app's
// base64 query entry and then asks the descriptor what it wants, so the tag id
// must survive encode/decode.
func TestIpNetworkTagSurvivesTheWire(t *testing.T) {
	desc := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_preferred,
		tagSpec{id: IpNetworkTypeID, value: nullValue})

	data, err := EncodeDescriptor(desc)
	require.NoError(t, err)
	decoded, err := DecodeDescriptor(data)
	require.NoError(t, err)
	assert.True(t, WantsIpNetwork(decoded))
}

func TestParseHostList(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"empty", "", []string{}},
		{"blanks", "  \n\t ", []string{}},
		{"one host", "example.com", []string{"example.com"}},
		{"commas and spaces", "a.example, b.example  c.example", []string{"a.example", "b.example", "c.example"}},
		{"newlines and semicolons", "a.example\nb.example;c.example", []string{"a.example", "b.example", "c.example"}},
		{"duplicates keep the first spelling", "Example.com, example.com", []string{"Example.com"}},
		{"ip literals", "93.184.216.34, 2001:db8::1", []string{"93.184.216.34", "2001:db8::1"}},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, ParseHostList(tc.in), tc.name)
	}
}
