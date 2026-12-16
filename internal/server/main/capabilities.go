package servermain

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"capnproto.org/go/capnp/v3"

	"zenhack.net/go/tempest/internal/common/powerbox"
	"zenhack.net/go/tempest/internal/common/types"
	"zenhack.net/go/tempest/internal/server/database"
)

// maxCapabilityLabelLen bounds the label the settings listing shows and the
// audit detail records. The label is app-supplied text rendered in the shell,
// so it is folded to one line and capped rather than passed through.
const maxCapabilityLabelLen = 200

// offeredCapabilities decodes the grain's cached ViewInfo matchRequests into
// the offered list (M8-02 R3). A missing, invalid or malformed cache is not an
// error: the listing simply has no offered capabilities, because the cache is
// populated by the app and may be arbitrary data.
func offeredCapabilities(tx database.Tx, grainID types.GrainID) []powerbox.OfferedCapability {
	viewInfo, ok, err := tx.GrainViewInfo(grainID)
	if err != nil || !ok || !viewInfo.IsValid() {
		return nil
	}
	descs, err := viewInfo.MatchRequests()
	if err != nil || !descs.IsValid() {
		return nil
	}
	return powerbox.OfferedFromDescriptors(descs)
}

// savedCapabilityKind classifies one saved sturdyRef row (M8-02 R4). A row
// with a canonical object id is an app object saved through SandstormApi.save
// (grainObject). A row that points at a grain but carries no object id is a
// saved view reference (grainView); Tempest's own save path never creates one,
// but imported or future rows of that shape classify this way. Anything else
// is unknown.
func savedCapabilityKind(c database.SavedCapability) string {
	if c.ObjectID.IsValid() {
		return "grainObject"
	}
	if c.GrainID != "" {
		return "grainView"
	}
	return "unknown"
}

// foldCapabilityLabel renders an app-supplied label as one bounded line:
// control characters and newlines become spaces, runs of whitespace collapse,
// and the result is capped to maxCapabilityLabelLen bytes on a rune boundary.
func foldCapabilityLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxCapabilityLabelLen {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if b.Len()+utf8.RuneLen(r) > maxCapabilityLabelLen {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// notifyDroppedObject tells the grain's app that an object lost its last
// reference (M4-03b's MainView.drop semantics), if the grain happens to be
// running. It deliberately does not start a container: a stopped grain will
// restore from the database next time and the advisory drop is not needed.
func (s *server) notifyDroppedObject(ctx context.Context, grainID types.GrainID, objectID capnp.Struct) error {
	var view *grainMainView
	s.state.With(func(st *serverState) {
		view = st.containers.viewForGrain(grainID)
	})
	return notifyMainViewDropped(ctx, view, grainID, objectID, s.log)
}
