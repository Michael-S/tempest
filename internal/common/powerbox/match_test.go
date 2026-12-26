package powerbox

import (
	"testing"

	"capnproto.org/go/capnp/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	pb "zenhack.net/go/tempest/capnp/powerbox"
)

// tagSpec describes one tag to build into a test descriptor. A nil value is a
// null AnyPointer, i.e. a "boolean" tag.
type tagSpec struct {
	id    uint64
	value func(t *testing.T, seg *capnp.Segment) capnp.Ptr
}

func nullValue(*testing.T, *capnp.Segment) capnp.Ptr { return capnp.Ptr{} }

func textValue(s string) func(*testing.T, *capnp.Segment) capnp.Ptr {
	return func(t *testing.T, seg *capnp.Segment) capnp.Ptr {
		t.Helper()
		text, err := capnp.NewText(seg, s)
		require.NoError(t, err)
		return text.ToPtr()
	}
}

func uint32ListValue(values ...uint32) func(*testing.T, *capnp.Segment) capnp.Ptr {
	return func(t *testing.T, seg *capnp.Segment) capnp.Ptr {
		t.Helper()
		list, err := capnp.NewUInt32List(seg, int32(len(values)))
		require.NoError(t, err)
		for i, v := range values {
			list.Set(i, v)
		}
		return list.ToPtr()
	}
}

func uint64ListValue(values ...uint64) func(*testing.T, *capnp.Segment) capnp.Ptr {
	return func(t *testing.T, seg *capnp.Segment) capnp.Ptr {
		t.Helper()
		list, err := capnp.NewUInt64List(seg, int32(len(values)))
		require.NoError(t, err)
		for i, v := range values {
			list.Set(i, v)
		}
		return list.ToPtr()
	}
}

// tagStructValue builds a PowerboxDescriptor.Tag struct as the tag value. It
// has one data word and one pointer, so it exercises both field kinds.
func tagStructValue(id uint64, text string) func(*testing.T, *capnp.Segment) capnp.Ptr {
	return func(t *testing.T, seg *capnp.Segment) capnp.Ptr {
		t.Helper()
		st, err := pb.NewPowerboxDescriptor_Tag(seg)
		require.NoError(t, err)
		st.SetId(id)
		if text != "" {
			text, err := capnp.NewText(seg, text)
			require.NoError(t, err)
			require.NoError(t, st.SetValue(text.ToPtr()))
		}
		return st.ToPtr()
	}
}

// tagStructListValue builds a list of Tag structs as the tag value, which the
// matching rules treat as a set.
func tagStructListValue(ids ...uint64) func(*testing.T, *capnp.Segment) capnp.Ptr {
	return func(t *testing.T, seg *capnp.Segment) capnp.Ptr {
		t.Helper()
		list, err := pb.NewPowerboxDescriptor_Tag_List(seg, int32(len(ids)))
		require.NoError(t, err)
		for i, id := range ids {
			list.At(i).SetId(id)
		}
		return list.ToPtr()
	}
}

// sizeOnlyStructValue builds an anonymous struct with the given size and no
// content. It is how the tests check that a struct a writer truncated (all
// fields zero) matches a wider one.
func sizeOnlyStructValue(size capnp.ObjectSize) func(*testing.T, *capnp.Segment) capnp.Ptr {
	return func(t *testing.T, seg *capnp.Segment) capnp.Ptr {
		t.Helper()
		st, err := capnp.NewStruct(seg, size)
		require.NoError(t, err)
		return st.ToPtr()
	}
}

func buildDescriptor(
	t *testing.T,
	quality pb.PowerboxDescriptor_MatchQuality,
	tags ...tagSpec,
) pb.PowerboxDescriptor {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	descriptor, err := pb.NewRootPowerboxDescriptor(seg)
	require.NoError(t, err)
	list, err := pb.NewPowerboxDescriptor_Tag_List(seg, int32(len(tags)))
	require.NoError(t, err)
	for i, tag := range tags {
		list.At(i).SetId(tag.id)
		if tag.value != nil {
			require.NoError(t, list.At(i).SetValue(tag.value(t, seg)))
		}
	}
	require.NoError(t, descriptor.SetTags(list))
	descriptor.SetQuality(quality)
	return descriptor
}

func TestDescriptorMatches(t *testing.T) {
	cases := []struct {
		name      string
		query     []tagSpec
		candidate []tagSpec
		want      bool
	}{
		{
			name:      "empty query matches any capability",
			query:     nil,
			candidate: []tagSpec{{id: 1}},
			want:      true,
		},
		{
			name:      "empty query matches empty candidate",
			query:     nil,
			candidate: nil,
			want:      true,
		},
		{
			name:      "non-empty query does not match empty candidate",
			query:     []tagSpec{{id: 1}},
			candidate: nil,
			want:      false,
		},
		{
			name:      "same id null values match",
			query:     []tagSpec{{id: 7}},
			candidate: []tagSpec{{id: 7}},
			want:      true,
		},
		{
			name:      "null query value is a wildcard",
			query:     []tagSpec{{id: 7}},
			candidate: []tagSpec{{id: 7, value: textValue("video/mp4")}},
			want:      true,
		},
		{
			name:      "null candidate value does not satisfy a text query",
			query:     []tagSpec{{id: 7, value: textValue("video/mp4")}},
			candidate: []tagSpec{{id: 7}},
			want:      false,
		},
		{
			name:      "equal text values match",
			query:     []tagSpec{{id: 7, value: textValue("video/mp4")}},
			candidate: []tagSpec{{id: 7, value: textValue("video/mp4")}},
			want:      true,
		},
		{
			name:      "different text values do not match",
			query:     []tagSpec{{id: 7, value: textValue("video/mp4")}},
			candidate: []tagSpec{{id: 7, value: textValue("audio/ogg")}},
			want:      false,
		},
		{
			name:      "different ids do not match even with equal values",
			query:     []tagSpec{{id: 7, value: textValue("x")}},
			candidate: []tagSpec{{id: 8, value: textValue("x")}},
			want:      false,
		},
		{
			name:  "every query tag must match, order irrelevant",
			query: []tagSpec{{id: 1}, {id: 2, value: textValue("x")}},
			candidate: []tagSpec{
				{id: 2, value: textValue("x")},
				{id: 1},
			},
			want: true,
		},
		{
			name:      "one unmatched query tag fails the conjunction",
			query:     []tagSpec{{id: 1}, {id: 2}},
			candidate: []tagSpec{{id: 1}},
			want:      false,
		},
		{
			name:      "extra candidate tags are ignored",
			query:     []tagSpec{{id: 1}},
			candidate: []tagSpec{{id: 1}, {id: 2}, {id: 3}},
			want:      true,
		},
		{
			name:  "duplicate candidate tags satisfy one query tag",
			query: []tagSpec{{id: 1}},
			candidate: []tagSpec{
				{id: 1},
				{id: 1},
			},
			want: true,
		},
		{
			name:      "equal struct values match",
			query:     []tagSpec{{id: 9, value: tagStructValue(1, "hello")}},
			candidate: []tagSpec{{id: 9, value: tagStructValue(1, "hello")}},
			want:      true,
		},
		{
			name:      "struct primitive fields must be identical",
			query:     []tagSpec{{id: 9, value: tagStructValue(1, "hello")}},
			candidate: []tagSpec{{id: 9, value: tagStructValue(2, "hello")}},
			want:      false,
		},
		{
			name:      "struct pointer fields must match recursively",
			query:     []tagSpec{{id: 9, value: tagStructValue(1, "hello")}},
			candidate: []tagSpec{{id: 9, value: tagStructValue(1, "goodbye")}},
			want:      false,
		},
		{
			name: "struct with omitted trailing pointer matches null",
			query: []tagSpec{{id: 9, value: sizeOnlyStructValue(capnp.ObjectSize{
				DataSize:     8,
				PointerCount: 0,
			})}},
			candidate: []tagSpec{{id: 9, value: sizeOnlyStructValue(capnp.ObjectSize{
				DataSize:     8,
				PointerCount: 1,
			})}},
			want: true,
		},
		{
			name:      "struct with omitted trailing word matches zero word",
			query:     []tagSpec{{id: 9, value: sizeOnlyStructValue(capnp.ObjectSize{})}},
			candidate: []tagSpec{{id: 9, value: sizeOnlyStructValue(capnp.ObjectSize{DataSize: 16})}},
			want:      true,
		},
		{
			name:      "struct and text value do not match",
			query:     []tagSpec{{id: 9, value: tagStructValue(1, "")}},
			candidate: []tagSpec{{id: 9, value: textValue("hello")}},
			want:      false,
		},
		{
			name:      "struct list values are sets",
			query:     []tagSpec{{id: 9, value: tagStructListValue(1, 2)}},
			candidate: []tagSpec{{id: 9, value: tagStructListValue(2, 1)}},
			want:      true,
		},
		{
			name:      "struct list value needs every query element",
			query:     []tagSpec{{id: 9, value: tagStructListValue(1, 2)}},
			candidate: []tagSpec{{id: 9, value: tagStructListValue(1, 3)}},
			want:      false,
		},
		{
			name:      "struct list candidate may have extra elements",
			query:     []tagSpec{{id: 9, value: tagStructListValue(1)}},
			candidate: []tagSpec{{id: 9, value: tagStructListValue(1, 2)}},
			want:      true,
		},
		{
			name:      "struct list candidate may not omit a query element",
			query:     []tagSpec{{id: 9, value: tagStructListValue(1, 2)}},
			candidate: []tagSpec{{id: 9, value: tagStructListValue(1)}},
			want:      false,
		},
		{
			name:      "primitive list values match exactly",
			query:     []tagSpec{{id: 9, value: uint32ListValue(1, 2, 3)}},
			candidate: []tagSpec{{id: 9, value: uint32ListValue(1, 2, 3)}},
			want:      true,
		},
		{
			name:      "primitive list order matters",
			query:     []tagSpec{{id: 9, value: uint32ListValue(1, 2)}},
			candidate: []tagSpec{{id: 9, value: uint32ListValue(2, 1)}},
			want:      false,
		},
		{
			name:      "primitive list length mismatch",
			query:     []tagSpec{{id: 9, value: uint32ListValue(1)}},
			candidate: []tagSpec{{id: 9, value: uint32ListValue(1, 2)}},
			want:      false,
		},
		{
			name:      "different list element types do not match",
			query:     []tagSpec{{id: 9, value: uint32ListValue(0x0102)}},
			candidate: []tagSpec{{id: 9, value: uint64ListValue(0x0102)}},
			want:      false,
		},
	}

	for _, c := range cases {
		testCase := c
		t.Run(testCase.name, func(t *testing.T) {
			query := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable, testCase.query...)
			candidate := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable, testCase.candidate...)
			assert.Equal(t, testCase.want, DescriptorMatches(query, candidate))
		})
	}
}

func TestDescriptorMatchesIgnoresQuality(t *testing.T) {
	query := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_preferred,
		tagSpec{id: 1, value: textValue("x")})
	candidate := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_unacceptable,
		tagSpec{id: 1, value: textValue("x")})
	assert.True(t, DescriptorMatches(query, candidate),
		"quality ranks candidates; it must not change whether they match")

	// The reverse direction and a preferred/acceptable mix behave the same.
	query.SetQuality(pb.PowerboxDescriptor_MatchQuality_unacceptable)
	candidate.SetQuality(pb.PowerboxDescriptor_MatchQuality_preferred)
	assert.True(t, DescriptorMatches(query, candidate))
}

func TestDescriptorMatchesNullDescriptor(t *testing.T) {
	valid := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable)
	assert.False(t, DescriptorMatches(pb.PowerboxDescriptor{}, valid))
	assert.False(t, DescriptorMatches(valid, pb.PowerboxDescriptor{}))
	assert.False(t, DescriptorMatches(pb.PowerboxDescriptor{}, pb.PowerboxDescriptor{}))
}

func TestDescriptorListMatches(t *testing.T) {
	query := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 3})
	_, seg := capnp.NewSingleSegmentMessage(nil)
	candidates, err := pb.NewPowerboxDescriptor_List(seg, 2)
	require.NoError(t, err)
	first, err := pb.NewPowerboxDescriptor(seg)
	require.NoError(t, err)
	firstTags, err := first.NewTags(1)
	require.NoError(t, err)
	firstTags.At(0).SetId(1)
	require.NoError(t, candidates.Set(0, first))
	second, err := pb.NewPowerboxDescriptor(seg)
	require.NoError(t, err)
	secondTags, err := second.NewTags(1)
	require.NoError(t, err)
	secondTags.At(0).SetId(3)
	require.NoError(t, candidates.Set(1, second))

	assert.True(t, DescriptorListMatches(query, candidates))
	secondListTags, err := candidates.At(1).Tags()
	require.NoError(t, err)
	secondListTags.At(0).SetId(4)
	assert.False(t, DescriptorListMatches(query, candidates))
}

// TestPowerboxDescriptorQualityMatching covers the schema's full match-quality
// rule: quality order is preferred > acceptable > unacceptable (never the
// numeric enum order), less-specific descriptors are eliminated, and the
// "files except video files" example works by specificity.
func TestPowerboxDescriptorQualityMatching(t *testing.T) {
	// QualityOrder must not follow the numeric enum values: preferred is 1,
	// acceptable 0, unacceptable 2 in the schema.
	assert.Equal(t, 0, QualityOrder(pb.PowerboxDescriptor_MatchQuality_preferred))
	assert.Equal(t, 1, QualityOrder(pb.PowerboxDescriptor_MatchQuality_acceptable))
	assert.Equal(t, 2, QualityOrder(pb.PowerboxDescriptor_MatchQuality_unacceptable))
	assert.Equal(t, 1, QualityOrder(pb.PowerboxDescriptor_MatchQuality(99)),
		"an unknown future value sorts as acceptable")

	// preferred query against an acceptable provision is a preferred match.
	q := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_preferred,
		tagSpec{id: 1, value: textValue("a")})
	p := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 1, value: textValue("a")})
	matched, quality := MatchDescriptorLists(
		[]pb.PowerboxDescriptor{q}, []pb.PowerboxDescriptor{p})
	require.True(t, matched)
	assert.Equal(t, pb.PowerboxDescriptor_MatchQuality_preferred, quality)

	// An unacceptable provision is never offered, even against a preferred query.
	pBad := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_unacceptable,
		tagSpec{id: 1, value: textValue("a")})
	matched, quality = MatchDescriptorLists(
		[]pb.PowerboxDescriptor{q}, []pb.PowerboxDescriptor{pBad})
	assert.True(t, matched, "the pair matches; quality is what filters it")
	assert.Equal(t, pb.PowerboxDescriptor_MatchQuality_unacceptable, quality)

	// "files except video files": query has File (acceptable) and File+video
	// (unacceptable). A video provision matches only the specific query after
	// the less-specific File is eliminated, so it is unacceptable; a non-video
	// file matches File and is acceptable.
	file := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 100, value: textValue("file")})
	videoQuery := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_unacceptable,
		tagSpec{id: 100, value: textValue("file")},
		tagSpec{id: 101, value: textValue("video")})
	videoProvision := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 100, value: textValue("file")},
		tagSpec{id: 101, value: textValue("video")})
	plainProvision := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 100, value: textValue("file")})

	matched, quality = MatchDescriptorLists(
		[]pb.PowerboxDescriptor{file, videoQuery},
		[]pb.PowerboxDescriptor{videoProvision})
	assert.True(t, matched)
	assert.Equal(t, pb.PowerboxDescriptor_MatchQuality_unacceptable, quality,
		"video files are excluded by the specific unacceptable query")

	matched, quality = MatchDescriptorLists(
		[]pb.PowerboxDescriptor{file, videoQuery},
		[]pb.PowerboxDescriptor{plainProvision})
	require.True(t, matched)
	assert.Equal(t, pb.PowerboxDescriptor_MatchQuality_acceptable, quality)

	// A less-specific provision is eliminated in favour of a more specific one:
	// File+video preferred provision beats a bare File enabled provision.
	preferredVideo := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 100, value: textValue("file")},
		tagSpec{id: 101, value: textValue("video")})
	preferredVideo.SetQuality(pb.PowerboxDescriptor_MatchQuality_preferred)
	plain2 := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 100, value: textValue("file")})
	qPlain := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 100, value: textValue("file")})
	// Provision specificity elimination picks the specific provision.
	matched, quality = MatchDescriptorLists(
		[]pb.PowerboxDescriptor{qPlain},
		[]pb.PowerboxDescriptor{plain2, preferredVideo})
	require.True(t, matched)
	assert.Equal(t, pb.PowerboxDescriptor_MatchQuality_acceptable, quality)

	// Specificity itself: File <= File+video, but not the reverse.
	assert.True(t, DescriptorLessOrEqualSpecific(file, videoProvision))
	assert.False(t, DescriptorLessOrEqualSpecific(videoProvision, file))
	assert.True(t, DescriptorStrictlyLessSpecific(file, videoProvision))
	assert.False(t, DescriptorStrictlyLessSpecific(file, file),
		"equal descriptors are not strictly less specific")

	// Null value in the left descriptor is a wildcard; null on the right only
	// matches null on the left.
	nullTag := buildDescriptor(t, pb.PowerboxDescriptor_MatchQuality_acceptable,
		tagSpec{id: 100})
	assert.True(t, DescriptorLessOrEqualSpecific(nullTag, plainProvision))
	assert.False(t, DescriptorLessOrEqualSpecific(plainProvision, nullTag))

	// MatchQuality works on encoded bytes and filters unacceptable matches.
	qBytes, err := EncodeDescriptor(videoQuery)
	require.NoError(t, err)
	pBytes, err := EncodeDescriptor(videoProvision)
	require.NoError(t, err)
	matched, _, err = MatchQuality([][]byte{qBytes}, [][]byte{pBytes})
	require.NoError(t, err)
	assert.False(t, matched)

	matched, _, err = MatchQuality(nil, [][]byte{pBytes})
	require.NoError(t, err)
	assert.False(t, matched, "empty query matches nothing")

	fileBytes, err := EncodeDescriptor(file)
	require.NoError(t, err)
	matched, quality, err = MatchQuality([][]byte{fileBytes}, [][]byte{pBytes})
	require.NoError(t, err)
	require.True(t, matched)
	assert.Equal(t, pb.PowerboxDescriptor_MatchQuality_acceptable, quality)
}
