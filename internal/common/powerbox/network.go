package powerbox

import (
	"strings"

	pb "zenhack.net/go/tempest/capnp/powerbox"
)

// IpNetworkTypeID is `IpNetwork`'s interface id from capnp/ip.capnp. By the
// PowerboxDescriptor.Tag convention (capnp/powerbox.capnp), a tag whose id is
// an interface type id means "the described capability implements this
// interface", so an app that wants outbound network access asks for a
// descriptor carrying this id.
const IpNetworkTypeID uint64 = 0xa982576b7a2a2040

// WantsIpNetwork reports whether desc asks for an `IpNetwork` capability.
//
// A descriptor is a conjunction of tags, so the answer is "yes" only when it
// has at least one tag and every tag names `IpNetwork`: a tag with any other id
// is a constraint this server's network capability cannot claim to satisfy. In
// practice a request carries exactly one tag, optionally with an
// `IpNetwork.PowerboxTag` value in `value`.
//
// A malformed descriptor asks for nothing: a tag list that cannot be read is
// not a network request, and the picker already reports malformed queries.
func WantsIpNetwork(desc pb.PowerboxDescriptor) bool {
	if !desc.IsValid() {
		return false
	}
	tags, err := desc.Tags()
	if err != nil || tags.Len() == 0 {
		return false
	}
	sawNetwork := false
	for i := 0; i < tags.Len(); i++ {
		if tags.At(i).Id() != IpNetworkTypeID {
			return false
		}
		sawNetwork = true
	}
	return sawNetwork
}

// ParseHostList turns what the user typed in the picker's host field into the
// list sent to the server. Hosts may be separated by commas, semicolons,
// whitespace or newlines, and case-insensitive duplicates are dropped. Syntax
// is not validated here: the server refuses anything the network policy would
// not reach, and it is the authority on what a host is.
func ParseHostList(text string) []string {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	seen := make(map[string]bool, len(fields))
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		key := strings.ToLower(field)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, field)
	}
	return out
}
