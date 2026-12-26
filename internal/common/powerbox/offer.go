package powerbox

import (
	"errors"

	"zenhack.net/go/tempest/capnp/external"
	utilcp "zenhack.net/go/tempest/capnp/util"
)

// Offer is a plain-Go copy of an external.OfferInfo: the data half of a
// powerbox offer, decoupled from the capnp message that delivered it. The
// shell keeps offers across renders, and the message is released when the RPC
// that carried it finishes, so nothing may keep a capnp struct.
//
// It lives here rather than in the wasm shell so the decoding is unit-tested:
// internal/browser/... is GOOS=js only, and the shell's offer dialog depends on
// these fields.
type Offer struct {
	// Token is the bearer token ExternalApi.acceptOffer takes. It is never
	// shown to the user and never logged.
	Token string

	// GrainID is the grain whose SessionContext made the offer: what the
	// "open in new tab" action opens.
	GrainID string

	// Title is a short noun phrase naming the offered object. Sandstorm's
	// convention is that a null title means "the grain's own title"; the
	// caller substitutes the grain title in that case.
	Title string

	// VerbPhrase describes what holding the capability lets the user do,
	// e.g. "can edit".
	VerbPhrase string

	// Description is a longer explanation, suitable for a tooltip.
	Description string

	// Tags are the descriptor's tag ids, so the shell can tell offers apart
	// without re-parsing a packed descriptor.
	Tags []uint64

	// Kind, ProviderID and Quality mirror OfferInfo @6-@8 (M17-12): the
	// offering source kind, its provider id, and the descriptor's match
	// quality name.
	Kind       string
	ProviderID string
	Quality    string
}

// ErrOfferInfoInvalid is returned when the OfferInfo a server sent is not a
// struct at all (a null or wrong-typed field). Callers should drop the event:
// there is no token to act on.
var ErrOfferInfoInvalid = errors.New("powerbox: offer info is not a struct")

// OfferFromInfo copies an OfferInfo into a plain struct. A missing or null
// localized-text field yields an empty string: the dialog renders what it has,
// and the token (the only field with authority) is always present in a
// well-formed offer.
func OfferFromInfo(info external.OfferInfo) (Offer, error) {
	if !info.IsValid() {
		return Offer{}, ErrOfferInfoInvalid
	}
	token, err := info.Token()
	if err != nil {
		return Offer{}, err
	}
	grainID, err := info.GrainId()
	if err != nil {
		return Offer{}, err
	}
	out := Offer{Token: token, GrainID: grainID}

	titlePtr, err := info.Title()
	if err != nil {
		return Offer{}, err
	}
	if out.Title, err = localizedText(titlePtr); err != nil {
		return Offer{}, err
	}
	verbPtr, err := info.VerbPhrase()
	if err != nil {
		return Offer{}, err
	}
	if out.VerbPhrase, err = localizedText(verbPtr); err != nil {
		return Offer{}, err
	}
	descriptionPtr, err := info.Description()
	if err != nil {
		return Offer{}, err
	}
	if out.Description, err = localizedText(descriptionPtr); err != nil {
		return Offer{}, err
	}

	tags, err := info.Tags()
	if err != nil {
		return Offer{}, err
	}
	if tags.Len() > 0 {
		out.Tags = make([]uint64, 0, tags.Len())
		for i := 0; i < tags.Len(); i++ {
			out.Tags = append(out.Tags, tags.At(i).Id())
		}
	}
	// Fields appended in M17-12. An older sender omits them, which reads as "".
	if kind, err := info.Kind(); err == nil {
		out.Kind = kind
	}
	if providerID, err := info.ProviderId(); err == nil {
		out.ProviderID = providerID
	}
	if quality, err := info.Quality(); err == nil {
		out.Quality = quality
	}
	return out, nil
}

// localizedText reads the display string from a Util.LocalizedText, preferring
// the default text. Localizations are ignored: the shell has no locale
// negotiation yet, and the default is what the server always sends.
func localizedText(text utilcp.LocalizedText) (string, error) {
	if !text.IsValid() {
		return "", nil
	}
	value, err := text.DefaultText()
	if err != nil {
		return "", err
	}
	return value, nil
}
