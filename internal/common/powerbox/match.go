// Package powerbox implements platform-side powerbox helpers that are shared
// between the server and the wasm shell. Matching is pure: it never touches
// the network or the database, so the same code decides in the server and in
// the browser whether a query descriptor is satisfied by a candidate.
package powerbox

import (
	"encoding/binary"

	"capnproto.org/go/capnp/v3"
	pb "zenhack.net/go/tempest/capnp/powerbox"
)

// DescriptorMatches reports whether a provision descriptor can satisfy a query
// descriptor.
//
// A descriptor is a conjunction of tags: every tag in the query must be
// matched by at least one tag in the candidate (capnp/powerbox.capnp, the
// `tags` field). An empty query tag list matches any capability, which the
// schema calls out as the "give me anything" query.
//
// `quality` is deliberately ignored: it ranks candidates and can mark a
// descriptor unacceptable for the picker's presentation, but it does not
// change whether a pair matches. Callers that present a list should sort by
// quality separately.
//
// Malformed descriptors (a pointer that cannot be read, a value that is a
// capability, ...) never match; there is no error to report because a bad
// query simply finds nothing.
func DescriptorMatches(query, candidate pb.PowerboxDescriptor) bool {
	if !query.IsValid() || !candidate.IsValid() {
		return false
	}
	queryTags, err := query.Tags()
	if err != nil {
		return false
	}
	candidateTags, err := candidate.Tags()
	if err != nil {
		return false
	}
	for i := 0; i < queryTags.Len(); i++ {
		if !tagListMatches(candidateTags, queryTags.At(i)) {
			return false
		}
	}
	return true
}

// DescriptorListMatches reports whether any descriptor in candidates matches
// query. It is the disjunction rule for a query list: a list of descriptors
// describes alternatives, and at least one must match.
func DescriptorListMatches(query pb.PowerboxDescriptor, candidates pb.PowerboxDescriptor_List) bool {
	for i := 0; i < candidates.Len(); i++ {
		if DescriptorMatches(query, candidates.At(i)) {
			return true
		}
	}
	return false
}

// QualityOrder maps a descriptor match quality to its preference rank:
// preferred is best (0), acceptable next (1), unacceptable last (2). The
// numeric enum values are NOT in this order (preferred is 1, acceptable 0,
// unacceptable 2), so callers must never compare the raw numbers. A future
// enum value unknown to this build is treated as acceptable so ordering keeps
// working rather than collapsing to zero.
func QualityOrder(q pb.PowerboxDescriptor_MatchQuality) int {
	switch q {
	case pb.PowerboxDescriptor_MatchQuality_preferred:
		return 0
	case pb.PowerboxDescriptor_MatchQuality_unacceptable:
		return 2
	case pb.PowerboxDescriptor_MatchQuality_acceptable:
		return 1
	default:
		return 1
	}
}

// DescriptorLessOrEqualSpecific reports whether descriptor a is less-or-equal
// specific to b: every tag of a is matched by some tag of b under the ordinary
// tag/value matcher (a null value in a is a wildcard; a null value in b only
// matches a null in a; struct recursion and struct-list sets apply).
//
// This is a conservative syntactic implication check: it never guesses tag
// values, so it can under-approximate (two descriptors that are semantically
// equal but syntactically different are not ordered) but never over-approximates.
func DescriptorLessOrEqualSpecific(a, b pb.PowerboxDescriptor) bool {
	if !a.IsValid() || !b.IsValid() {
		// Only a valid descriptor can be ordered; null descriptors are never
		// considered more specific than anything.
		return a.IsValid() == b.IsValid() && !a.IsValid()
	}
	aTags, err := a.Tags()
	if err != nil {
		return false
	}
	bTags, err := b.Tags()
	if err != nil {
		return false
	}
	for i := 0; i < aTags.Len(); i++ {
		if !tagListMatches(bTags, aTags.At(i)) {
			return false
		}
	}
	return true
}

// DescriptorStrictlyLessSpecific reports whether a is less specific than b:
// a <= b and not b <= a. Equal descriptors are not strictly less specific.
func DescriptorStrictlyLessSpecific(a, b pb.PowerboxDescriptor) bool {
	return DescriptorLessOrEqualSpecific(a, b) && !DescriptorLessOrEqualSpecific(b, a)
}

// pairQuality is the match quality of one (query, provision) pair. The query
// descriptor drives the preference (an app cannot promote itself by marking
// its own provisions preferred); a provision marked unacceptable is refused
// because the providing app says it does not really support it.
func pairQuality(query, provision pb.PowerboxDescriptor) pb.PowerboxDescriptor_MatchQuality {
	if provision.Quality() == pb.PowerboxDescriptor_MatchQuality_unacceptable {
		return pb.PowerboxDescriptor_MatchQuality_unacceptable
	}
	return query.Quality()
}

// MatchDescriptorLists applies the schema's full matching rule to a query list
// and a provision list: it enumerates matching (query, provision) pairs,
// discards a pair whose query descriptor is strictly less specific than
// another matching query descriptor or whose provision descriptor is strictly
// less specific than another matching provision descriptor, and chooses the
// best match quality (preferred > acceptable > unacceptable) among what
// remains. Ties keep the first pair in query order, then provision order.
//
// An empty query matches nothing here (the shell reports that to the app
// rather than presenting every capability).
func MatchDescriptorLists(
	query, provisions []pb.PowerboxDescriptor,
) (bool, pb.PowerboxDescriptor_MatchQuality) {
	if len(query) == 0 {
		return false, pb.PowerboxDescriptor_MatchQuality_acceptable
	}

	type pair struct{ qi, pi int }
	var pairs []pair
	for qi, q := range query {
		if !q.IsValid() {
			continue
		}
		for pi, p := range provisions {
			if !p.IsValid() {
				continue
			}
			if DescriptorMatches(q, p) {
				pairs = append(pairs, pair{qi, pi})
			}
		}
	}
	if len(pairs) == 0 {
		return false, pb.PowerboxDescriptor_MatchQuality_acceptable
	}

	// A matching descriptor participates in elimination only if it appears in
	// at least one matching pair.
	queryMatched := make([]bool, len(query))
	provisionMatched := make([]bool, len(provisions))
	for _, pr := range pairs {
		queryMatched[pr.qi] = true
		provisionMatched[pr.pi] = true
	}

	lessSpecificQuery := func(i, other int) bool {
		return DescriptorStrictlyLessSpecific(query[i], query[other])
	}
	lessSpecificProvision := func(i, other int) bool {
		return DescriptorStrictlyLessSpecific(provisions[i], provisions[other])
	}

	var best pb.PowerboxDescriptor_MatchQuality
	haveBest := false
	for _, pr := range pairs {
		eliminated := false
		for other := range query {
			if other != pr.qi && queryMatched[other] && lessSpecificQuery(pr.qi, other) {
				eliminated = true
				break
			}
		}
		if !eliminated {
			for other := range provisions {
				if other != pr.pi && provisionMatched[other] && lessSpecificProvision(pr.pi, other) {
					eliminated = true
					break
				}
			}
		}
		if eliminated {
			continue
		}
		q := pairQuality(query[pr.qi], provisions[pr.pi])
		if !haveBest || QualityOrder(q) < QualityOrder(best) {
			best = q
			haveBest = true
		}
	}
	if !haveBest {
		return false, pb.PowerboxDescriptor_MatchQuality_acceptable
	}
	return true, best
}

// MatchQuality is the quality-aware form of MatchQuery: it decodes the query
// and provision descriptor bytes and runs MatchDescriptorLists. The bool is
// true when a matching pair survived specificity elimination and its quality
// is not unacceptable; the quality is reported either way so a caller can
// filter unacceptable matches. A decode error is returned as an error, same
// as MatchQuery.
func MatchQuality(query, provisions [][]byte) (bool, pb.PowerboxDescriptor_MatchQuality, error) {
	if len(query) == 0 {
		return false, pb.PowerboxDescriptor_MatchQuality_acceptable, nil
	}
	decodedProvisions := make([]pb.PowerboxDescriptor, 0, len(provisions))
	for _, data := range provisions {
		d, err := DecodeDescriptor(data)
		if err != nil {
			return false, pb.PowerboxDescriptor_MatchQuality_acceptable, err
		}
		if capnp.Struct(d).IsValid() {
			decodedProvisions = append(decodedProvisions, d)
		}
	}
	decodedQuery := make([]pb.PowerboxDescriptor, 0, len(query))
	for _, data := range query {
		q, err := DecodeDescriptor(data)
		if err != nil {
			return false, pb.PowerboxDescriptor_MatchQuality_acceptable, err
		}
		if capnp.Struct(q).IsValid() {
			decodedQuery = append(decodedQuery, q)
		}
	}
	matched, quality := MatchDescriptorLists(decodedQuery, decodedProvisions)
	if !matched || quality == pb.PowerboxDescriptor_MatchQuality_unacceptable {
		return false, quality, nil
	}
	return true, quality, nil
}

// tagListMatches reports whether at least one of tags matches query.
func tagListMatches(tags pb.PowerboxDescriptor_Tag_List, query pb.PowerboxDescriptor_Tag) bool {
	for i := 0; i < tags.Len(); i++ {
		if tagsMatch(query, tags.At(i)) {
			return true
		}
	}
	return false
}

func tagsMatch(query, candidate pb.PowerboxDescriptor_Tag) bool {
	if query.Id() != candidate.Id() {
		return false
	}
	queryValue, err := query.Value()
	if err != nil {
		return false
	}
	candidateValue, err := candidate.Value()
	if err != nil {
		return false
	}
	return valuesMatch(queryValue, candidateValue)
}

// valuesMatch implements the value-matching algorithm from
// capnp/powerbox.capnp:
//
//   - a null query value is a wildcard;
//   - a null candidate value does not satisfy a non-null query;
//   - pointers of different kinds do not match;
//   - structs match when their data sections agree bit for bit and their
//     pointer fields match recursively;
//   - lists of non-struct elements match exactly;
//   - lists of structs are sets.
func valuesMatch(query, candidate capnp.Ptr) bool {
	if !query.IsValid() {
		return true
	}
	if !candidate.IsValid() {
		return false
	}

	queryStruct, candidateStruct := query.Struct(), candidate.Struct()
	if queryStruct.IsValid() || candidateStruct.IsValid() {
		return queryStruct.IsValid() && candidateStruct.IsValid() &&
			structsMatch(queryStruct, candidateStruct)
	}

	queryList, candidateList := query.List(), candidate.List()
	if queryList.IsValid() || candidateList.IsValid() {
		return queryList.IsValid() && candidateList.IsValid() &&
			listsMatch(queryList, candidateList)
	}

	// A capability-valued tag carries no stable, comparable identity across
	// connections, so a non-null capability never matches another value.
	return false
}

// structsMatch compares two structs field by field. The data sections are
// compared word for word; a word beyond the end of a struct reads as zero,
// which is how Cap'n Proto treats fields a truncated struct omits. Pointer
// fields are matched recursively, and a pointer the struct does not have also
// reads as null.
func structsMatch(query, candidate capnp.Struct) bool {
	querySize, candidateSize := query.Size(), candidate.Size()

	maxData := querySize.DataSize
	if candidateSize.DataSize > maxData {
		maxData = candidateSize.DataSize
	}
	words := maxData / 8
	for i := capnp.Size(0); i < words; i++ {
		off := capnp.DataOffset(i * 8)
		if query.Uint64(off) != candidate.Uint64(off) {
			return false
		}
	}
	for off := capnp.DataOffset(words * 8); off < capnp.DataOffset(maxData); off++ {
		if query.Uint8(off) != candidate.Uint8(off) {
			return false
		}
	}

	maxPtrs := querySize.PointerCount
	if candidateSize.PointerCount > maxPtrs {
		maxPtrs = candidateSize.PointerCount
	}
	for i := uint16(0); i < maxPtrs; i++ {
		queryPtr, err := query.Ptr(i)
		if err != nil {
			return false
		}
		candidatePtr, err := candidate.Ptr(i)
		if err != nil {
			return false
		}
		if !valuesMatch(queryPtr, candidatePtr) {
			return false
		}
	}
	return true
}

// listsMatch compares two lists. Lists of structs are sets: every query
// element must match some candidate element, and the lengths may differ
// (the query set is a subset of the candidate set). Lists of anything else
// match exactly, element for element, in order.
func listsMatch(query, candidate capnp.List) bool {
	// Cap'n Proto encodes the element kind in the list pointer, and a struct
	// (composite) list is the only kind the schema treats as a set. The
	// canonical encoding preserves the element kind, and List does not expose
	// it directly.
	queryBytes, err := canonicalListBytes(query)
	if err != nil {
		return false
	}
	candidateBytes, err := canonicalListBytes(candidate)
	if err != nil {
		return false
	}
	if structList(queryBytes) != structList(candidateBytes) {
		return false
	}

	if structList(queryBytes) {
		// Set semantics: no length comparison and no ordering. An empty
		// query list is a subset of anything.
		for i := 0; i < query.Len(); i++ {
			matched := false
			for j := 0; j < candidate.Len(); j++ {
				if structsMatch(query.Struct(i), candidate.Struct(j)) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		return true
	}

	// Primitive or pointer lists: exact contents. The canonical encoding
	// includes the element type, length and padding-normalised contents, but
	// compare the lengths explicitly so the rule reads the way the schema
	// states it.
	if query.Len() != candidate.Len() {
		return false
	}
	for i := range queryBytes {
		if queryBytes[i] != candidateBytes[i] {
			return false
		}
	}
	return true
}

// structList reports whether canonicalListBytes' output holds a composite
// (struct) list. The canonical encoding starts with the root pointer word, and
// the wrapper root struct has no data section, so its first and only pointer
// is the second word. A list pointer's low two bits are 0b01 and the element
// size code lives in bits 32-34 of the pointer word; 7 means composite.
func structList(canonical []byte) bool {
	if len(canonical) < 16 {
		return false
	}
	// The word at offset 8 is the wrapper struct's pointer field.
	pointer := binary.LittleEndian.Uint64(canonical[8:16])
	const listPointer = 1
	if pointer&3 != listPointer {
		return false
	}
	const compositeElementSize = 7
	return uint8(pointer>>32)&7 == compositeElementSize
}

// canonicalListBytes encodes a list as the canonical form of a struct that
// holds only that list pointer. capnp.Canonicalize trims trailing zero words
// and pointers, so two equal lists encode identically regardless of how they
// were built.
func canonicalListBytes(list capnp.List) ([]byte, error) {
	_, seg := capnp.NewSingleSegmentMessage(nil)
	root, err := capnp.NewRootStruct(seg, capnp.ObjectSize{PointerCount: 1})
	if err != nil {
		return nil, err
	}
	if err := root.SetPtr(0, list.ToPtr()); err != nil {
		return nil, err
	}
	return capnp.Canonicalize(root)
}
