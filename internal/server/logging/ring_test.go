package logging

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func texts(lines []Line) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Text
	}
	return out
}

func TestRingSplitsLines(t *testing.T) {
	r := NewRing(0)
	_, _ = r.WriteStream("stdout", []byte("a\nb"))
	_, _ = r.WriteStream("stdout", []byte("c\n"))
	lines, next := r.Lines(0)
	assert.Equal(t, []string{"a", "bc"}, texts(lines))
	assert.Equal(t, uint64(2), next)
	assert.Equal(t, uint64(1), lines[0].Seq)
	assert.Equal(t, uint64(2), lines[1].Seq)
}

func TestRingSeparatesStreamsMidLine(t *testing.T) {
	r := NewRing(0)
	_, _ = r.WriteStream("stdout", []byte("out"))
	_, _ = r.WriteStream("stderr", []byte("err\n"))
	_, _ = r.WriteStream("stdout", []byte("put\n"))
	lines, _ := r.Lines(0)
	require.Len(t, lines, 2)
	// The stderr line completes first and must not be glued to stdout's
	// partial line.
	assert.Equal(t, "err", lines[0].Text)
	assert.Equal(t, "stderr", lines[0].Stream)
	assert.Equal(t, "output", lines[1].Text)
	assert.Equal(t, "stdout", lines[1].Stream)
}

func TestRingStripsCarriageReturn(t *testing.T) {
	r := NewRing(0)
	_, _ = r.WriteStream("stdout", []byte("hello\r\n"))
	lines, _ := r.Lines(0)
	require.Len(t, lines, 1)
	assert.Equal(t, "hello", lines[0].Text)
}

func TestRingEvictsByLines(t *testing.T) {
	r := NewRing(2)
	for _, s := range []string{"one\n", "two\n", "three\n"} {
		_, _ = r.WriteStream("stdout", []byte(s))
	}
	lines, next := r.Lines(0)
	assert.Equal(t, []string{"two", "three"}, texts(lines))
	assert.Equal(t, uint64(3), next, "sequence numbers survive eviction")
}

func TestRingEvictsByBytes(t *testing.T) {
	r := NewRing(1000)
	r.maxBytes = 10
	_, _ = r.WriteStream("stdout", []byte("12345\n"))
	_, _ = r.WriteStream("stdout", []byte("67890\n"))
	_, _ = r.WriteStream("stdout", []byte("abcde\n"))
	lines, _ := r.Lines(0)
	// The last two lines fit in 10 bytes; the first is gone.
	assert.Equal(t, []string{"67890", "abcde"}, texts(lines))
}

func TestRingSinceSeq(t *testing.T) {
	r := NewRing(0)
	_, _ = r.WriteStream("stdout", []byte("a\nb\nc\n"))
	all, last := r.Lines(0)
	assert.Len(t, all, 3)
	assert.Equal(t, uint64(3), last)

	newer, last := r.Lines(all[0].Seq)
	assert.Equal(t, []string{"b", "c"}, texts(newer))
	assert.Equal(t, uint64(3), last)

	none, last := r.Lines(last)
	assert.Empty(t, none)
	assert.Equal(t, uint64(3), last)
}

func TestRingTruncatesLongLines(t *testing.T) {
	r := NewRing(0)
	_, _ = r.WriteStream("stdout", []byte(strings.Repeat("x", maxLineBytes+100)+"\n"))
	lines, _ := r.Lines(0)
	require.Len(t, lines, 1)
	assert.Len(t, lines[0].Text, maxLineBytes)
}

func TestRingSplitsUnterminatedLongLine(t *testing.T) {
	// A line that never ends must not grow the partial buffer without
	// bound; it is filed in maxLineBytes chunks as it arrives.
	r := NewRing(0)
	_, _ = r.WriteStream("stdout", []byte(strings.Repeat("y", maxLineBytes+5)))
	lines, _ := r.Lines(0)
	require.Len(t, lines, 1)
	assert.Len(t, lines[0].Text, maxLineBytes)
	assert.Len(t, r.partial["stdout"], 5,
		"the tail is still an incomplete line")
}

// TestRingBytesAndLineCount covers M9-01 R2: the byte and line counters stay
// within the ring's bounds and drop as evicted lines leave (by count and by
// bytes).
func TestRingBytesAndLineCount(t *testing.T) {
	r := NewRing(3)
	assert.Equal(t, 0, r.Bytes())
	assert.Equal(t, 0, r.LineCount())

	_, _ = r.WriteStream("stdout", []byte("abcd\n"))
	assert.Equal(t, 4, r.Bytes())
	assert.Equal(t, 1, r.LineCount())

	_, _ = r.WriteStream("stdout", []byte("efgh\n"))
	_, _ = r.WriteStream("stdout", []byte("ijkl\n"))
	assert.Equal(t, 12, r.Bytes())
	assert.Equal(t, 3, r.LineCount())

	// A fourth line evicts the oldest: 12 - 4 + 4.
	_, _ = r.WriteStream("stdout", []byte("mnop\n"))
	assert.Equal(t, 12, r.Bytes())
	assert.Equal(t, 3, r.LineCount())

	// Eviction by bytes: only the last line fits in 5 bytes.
	r.maxBytes = 5
	_, _ = r.WriteStream("stdout", []byte("12345\n"))
	_, _ = r.WriteStream("stdout", []byte("67890\n"))
	assert.Equal(t, 5, r.Bytes())
	assert.Equal(t, 1, r.LineCount())

	// An incomplete line is not counted until its newline is filed.
	r2 := NewRing(10)
	_, _ = r2.WriteStream("stdout", []byte("partial"))
	assert.Equal(t, 0, r2.Bytes())
	assert.Equal(t, 0, r2.LineCount())
	_, _ = r2.WriteStream("stdout", []byte("\n"))
	assert.Equal(t, 7, r2.Bytes())
	assert.Equal(t, 1, r2.LineCount())
}

func TestRingConcurrentWriters(t *testing.T) {
	r := NewRing(100)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		stream := "stdout"
		if i%2 == 1 {
			stream = "stderr"
		}
		go func(i int, stream string) {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				fmt.Fprintf(r.WriterFor(stream), "line %d %d\n", i, j)
				if j%100 == 0 {
					r.Lines(0)
				}
			}
		}(i, stream)
	}
	wg.Wait()
	lines, next := r.Lines(0)
	assert.Equal(t, uint64(4000), next)
	assert.LessOrEqual(t, len(lines), 100)
	// Every retained line must be a whole line from one writer, and the
	// sequence numbers must be strictly increasing.
	for i, l := range lines {
		assert.True(t, strings.HasPrefix(l.Text, "line "), "corrupt line %q", l.Text)
		if i > 0 {
			assert.Greater(t, l.Seq, lines[i-1].Seq)
		}
	}
}
