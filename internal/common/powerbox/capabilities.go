package powerbox

import (
	"fmt"

	apisession "zenhack.net/go/tempest/capnp/api-session"
	"zenhack.net/go/tempest/capnp/grain"
	pb "zenhack.net/go/tempest/capnp/powerbox"
)

// DescriptorIsUiView reports whether a powerbox descriptor describes a
// Grain.UiView capability: one of its tags has the UiView interface id. Used
// to refuse attaching any other kind of capability to a target grain
// (M17-13).
func DescriptorIsUiView(desc pb.PowerboxDescriptor) bool {
	if !desc.IsValid() {
		return false
	}
	tags, err := desc.Tags()
	if err != nil || !tags.IsValid() {
		return false
	}
	for i := 0; i < tags.Len(); i++ {
		if tags.At(i).Id() == grain.UiView_TypeID {
			return true
		}
	}
	return false
}

// OfferedTag is a plain-Go summary of one tag in a powerbox descriptor, as
// shown on the grain settings page (M8-02). It contains only fields Tempest
// knows how to decode: the arbitrary AnyPointer a tag value may carry is
// never passed through to the browser.
type OfferedTag struct {
	// ID is the tag id in hexadecimal, e.g. "0x0000000000000000".
	ID string
	// InterfaceName is the known interface name when ID names one Tempest
	// recognises, else empty.
	InterfaceName string
	// CanonicalURL and Authentication are decoded ApiSession.PowerboxTag
	// fields. They are empty when the tag is not an ApiSession tag or has no
	// value.
	CanonicalURL   string
	Authentication string
	// OAuthRequired is true when an ApiSession tag carries an oauthScopes
	// list (even an empty one): the API requires OAuth authentication.
	OAuthRequired bool
	// OAuthScopes holds the decoded scope names.
	OAuthScopes []string
	// Unreadable is true when the tag has a non-null value that cannot be
	// decoded as the struct its id names. The tag is still listed so the
	// offer stays visible.
	Unreadable bool
}

// OfferedCapability is one descriptor in a grain's offered capability list
// (M8-02), with its tags decoded.
type OfferedCapability struct {
	// Quality is the descriptor's match quality ("preferred", "acceptable",
	// or the enum name of a future value).
	Quality string
	Tags    []OfferedTag
}

// knownInterfaceNames maps interface type ids Tempest knows to the name shown
// in the settings page. A tag id that is an interface type id by convention
// means "the described capability implements this interface".
var knownInterfaceNames = map[uint64]string{
	apisession.ApiSession_TypeID: "ApiSession",
	IpNetworkTypeID:              "IpNetwork",
	grain.UiView_TypeID:          "UiView",
}

// OfferedFromDescriptors decodes a grain's cached ViewInfo.matchRequests into
// the offered list the settings page renders. Descriptors whose quality is
// "unacceptable" are omitted, mirroring Sandstorm's offeredCapabilityFields.
// Descriptors that cannot be decoded at all are skipped rather than failed:
// the list comes from an untrusted app.
func OfferedFromDescriptors(descs pb.PowerboxDescriptor_List) []OfferedCapability {
	var out []OfferedCapability
	for i := 0; i < descs.Len(); i++ {
		desc := descs.At(i)
		if !desc.IsValid() {
			continue
		}
		if desc.Quality() == pb.PowerboxDescriptor_MatchQuality_unacceptable {
			continue
		}
		oc := OfferedCapability{Quality: desc.Quality().String()}
		tags, err := desc.Tags()
		if err == nil && tags.IsValid() {
			for j := 0; j < tags.Len(); j++ {
				oc.Tags = append(oc.Tags, summarizeTag(tags.At(j)))
			}
		}
		out = append(out, oc)
	}
	return out
}

// summarizeTag decodes one tag. Every read is defensive: the payload is an
// app-supplied AnyPointer, and a malformed one must surface as
// Unreadable rather than panic or leak the pointer.
func summarizeTag(tag pb.PowerboxDescriptor_Tag) (out OfferedTag) {
	id := tag.Id()
	out.ID = fmt.Sprintf("0x%016x", id)
	out.InterfaceName = knownInterfaceNames[id]

	if !tag.HasValue() {
		return out
	}
	ptr, err := tag.Value()
	if err != nil || !ptr.IsValid() {
		out.Unreadable = true
		return out
	}
	// Only ApiSession.PowerboxTag is decoded. A value on any other tag id is
	// an opaque app payload Tempest cannot describe.
	if id != apisession.ApiSession_TypeID {
		out.Unreadable = true
		return out
	}
	st := ptr.Struct()
	if !st.IsValid() {
		out.Unreadable = true
		return out
	}
	defer func() {
		if recover() != nil {
			out = OfferedTag{ID: out.ID, InterfaceName: out.InterfaceName, Unreadable: true}
		}
	}()
	api := apisession.ApiSession_PowerboxTag(st)
	url, err := api.CanonicalUrl()
	if err != nil {
		out.Unreadable = true
		return out
	}
	auth, err := api.Authentication()
	if err != nil {
		out.Unreadable = true
		return out
	}
	out.CanonicalURL = url
	out.Authentication = auth
	if api.HasOauthScopes() {
		out.OAuthRequired = true
		scopes, err := api.OauthScopes()
		if err != nil {
			out.Unreadable = true
			return out
		}
		if scopes.IsValid() {
			for k := 0; k < scopes.Len(); k++ {
				name, err := scopes.At(k).Name()
				if err != nil {
					out.Unreadable = true
					return out
				}
				if name != "" {
					out.OAuthScopes = append(out.OAuthScopes, name)
				}
			}
		}
	}
	return out
}
