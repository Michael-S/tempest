package powerbox

import (
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"zenhack.net/go/tempest/capnp/external"
	utilcp "zenhack.net/go/tempest/capnp/util"
)

// buildOfferInfo constructs an OfferInfo the way setOfferInfo fills one:
// title, verb phrase, description and tag ids, in their own message.
func buildOfferInfo(t *testing.T, token, grainID, title, verb, description string, tagIDs []uint64) external.OfferInfo {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	info, err := external.NewRootOfferInfo(seg)
	require.NoError(t, err)
	require.NoError(t, info.SetToken(token))
	require.NoError(t, info.SetGrainId(grainID))
	setText := func(setter func(utilcp.LocalizedText) error, value string) {
		t.Helper()
		text, err := utilcp.NewLocalizedText(seg)
		require.NoError(t, err)
		require.NoError(t, text.SetDefaultText(value))
		require.NoError(t, setter(text))
	}
	setText(info.SetTitle, title)
	setText(info.SetVerbPhrase, verb)
	setText(info.SetDescription, description)
	tags, err := info.NewTags(int32(len(tagIDs)))
	require.NoError(t, err)
	for i, id := range tagIDs {
		tags.At(i).SetId(id)
	}
	return info
}

// TestOfferFromInfoCopiesFields pins the shell's view of an OfferInfo: the
// token, the offering grain, the display strings and the tag ids.
func TestOfferFromInfoCopiesFields(t *testing.T) {
	info := buildOfferInfo(t, "tok-123", "grain123", "Budget 2027", "can edit", "A spreadsheet",
		[]uint64{0xa1b2c3d4e5f60718, 42})

	offer, err := OfferFromInfo(info)
	require.NoError(t, err)
	assert.Equal(t, "tok-123", offer.Token)
	assert.Equal(t, "grain123", offer.GrainID)
	assert.Equal(t, "Budget 2027", offer.Title)
	assert.Equal(t, "can edit", offer.VerbPhrase)
	assert.Equal(t, "A spreadsheet", offer.Description)
	assert.Equal(t, []uint64{0xa1b2c3d4e5f60718, 42}, offer.Tags)
}

// TestOfferFromInfoAllowsMissingDisplayText covers an app that offers a bare
// capability: the display fields may be null, and the token still decodes. The
// dialog falls back to the grain title in that case.
func TestOfferFromInfoAllowsMissingDisplayText(t *testing.T) {
	_, seg := capnp.NewSingleSegmentMessage(nil)
	info, err := external.NewRootOfferInfo(seg)
	require.NoError(t, err)
	require.NoError(t, info.SetToken("tok-456"))
	require.NoError(t, info.SetGrainId("grain123"))

	offer, err := OfferFromInfo(info)
	require.NoError(t, err)
	assert.Equal(t, "tok-456", offer.Token)
	assert.Empty(t, offer.Title)
	assert.Empty(t, offer.VerbPhrase)
	assert.Empty(t, offer.Description)
	assert.Empty(t, offer.Tags)
}

// TestOfferFromInfoRejectsNull checks that a null OfferInfo is an error rather
// than an offer with an empty token.
func TestOfferFromInfoRejectsNull(t *testing.T) {
	_, err := OfferFromInfo(external.OfferInfo{})
	assert.ErrorIs(t, err, ErrOfferInfoInvalid)
}
