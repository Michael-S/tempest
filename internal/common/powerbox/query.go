package powerbox

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"capnproto.org/go/capnp/v3"
	pb "zenhack.net/go/tempest/capnp/powerbox"
)

// ErrBadQuery is returned when an app's postMessage powerbox query, or a
// grain's cached matchRequests, cannot be decoded. The entries arrive from an
// app, which is untrusted: a malformed one is a normal error, not a panic.
var ErrBadQuery = errors.New("powerbox: malformed descriptor")

// EncodeDescriptor copies src into a message of its own and returns the
// unpacked bytes. Cap'n Proto structs point into the message that delivered
// them, which the caller releases; the returned bytes are safe to keep in the
// shell's model and decode again later with DecodeDescriptor.
func EncodeDescriptor(src pb.PowerboxDescriptor) ([]byte, error) {
	if !capnp.Struct(src).IsValid() {
		return nil, nil
	}
	_, seg := capnp.NewSingleSegmentMessage(nil)
	dst, err := capnp.NewRootStruct(seg, capnp.Struct(src).Size())
	if err != nil {
		return nil, err
	}
	if err := dst.CopyFrom(capnp.Struct(src)); err != nil {
		return nil, err
	}
	return dst.Message().Marshal()
}

// DecodeDescriptor decodes bytes produced by EncodeDescriptor (or a
// single-entry query decoded by DecodeQueryEntry) into a descriptor. The
// returned struct owns its message, so it stays valid as long as the caller
// keeps it.
func DecodeDescriptor(data []byte) (pb.PowerboxDescriptor, error) {
	if len(data) == 0 {
		return pb.PowerboxDescriptor{}, nil
	}
	msg, err := capnp.Unmarshal(data)
	if err != nil {
		return pb.PowerboxDescriptor{}, fmt.Errorf("%w: %v", ErrBadQuery, err)
	}
	d, err := pb.ReadRootPowerboxDescriptor(msg)
	if err != nil {
		return pb.PowerboxDescriptor{}, fmt.Errorf("%w: %v", ErrBadQuery, err)
	}
	if !capnp.Struct(d).IsValid() {
		return pb.PowerboxDescriptor{}, fmt.Errorf("%w: empty descriptor", ErrBadQuery)
	}
	return d, nil
}

// DecodeQueryEntry decodes one entry of an app's postMessage
// `powerboxRequest.query` list: base64 of a packed PowerboxDescriptor, as
// produced by `spk query`. Both standard and URL-safe base64 are accepted
// (the schema documentation promises URL-safe tokens, while the reference
// shell's decoder accepts either), with or without padding. The result is
// normalized to unpacked standalone bytes so the rest of the code has one
// representation.
func DecodeQueryEntry(entry string) ([]byte, error) {
	raw, err := decodeBase64(entry)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadQuery, err)
	}
	msg, err := capnp.UnmarshalPacked(raw)
	if err != nil {
		// Some senders pass an unpacked message; accept that too rather
		// than rejecting an app that works against Sandstorm.
		msg, err = capnp.Unmarshal(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadQuery, err)
		}
	}
	d, err := pb.ReadRootPowerboxDescriptor(msg)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadQuery, err)
	}
	if !capnp.Struct(d).IsValid() {
		return nil, fmt.Errorf("%w: empty descriptor", ErrBadQuery)
	}
	// Normalize: copy out of the decoded message, same as EncodeDescriptor.
	return EncodeDescriptor(d)
}

// DecodeQuery decodes every entry of an app's query list. A bad entry fails
// the whole query: silently dropping part of a query would show the user a
// narrower set of candidates than the app asked for.
func DecodeQuery(entries []string) ([][]byte, error) {
	out := make([][]byte, 0, len(entries))
	for _, entry := range entries {
		data, err := DecodeQueryEntry(entry)
		if err != nil {
			return nil, err
		}
		out = append(out, data)
	}
	return out, nil
}

// MatchQuery reports whether any descriptor in query matches any descriptor
// in provisions. A query is a disjunction and so is a provision list: one
// matching pair is enough (see capnp/powerbox.capnp). An empty query matches
// nothing here; the shell reports that to the app rather than showing every
// grain.
func MatchQuery(query, provisions [][]byte) (bool, error) {
	if len(query) == 0 {
		return false, nil
	}
	decodedProvisions := make([]pb.PowerboxDescriptor, 0, len(provisions))
	for _, data := range provisions {
		d, err := DecodeDescriptor(data)
		if err != nil {
			return false, err
		}
		if capnp.Struct(d).IsValid() {
			decodedProvisions = append(decodedProvisions, d)
		}
	}
	for _, data := range query {
		q, err := DecodeDescriptor(data)
		if err != nil {
			return false, err
		}
		for _, provision := range decodedProvisions {
			if DescriptorMatches(q, provision) {
				return true, nil
			}
		}
	}
	return false, nil
}

func decodeBase64(entry string) ([]byte, error) {
	entry = strings.TrimSpace(entry)
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if raw, err := enc.DecodeString(entry); err == nil {
			return raw, nil
		}
	}
	return nil, errors.New("not valid base64")
}
