package logging

import (
	"bytes"
	"io"
	"sync"
	"time"
)

const (
	// DefaultMaxLines is the number of lines NewRing keeps when the caller
	// does not care to choose.
	DefaultMaxLines = 1000

	// DefaultMaxBytes bounds the memory one ring may use for line text.
	//
	// The line count alone is not a useful bound: 1000 lines of 8 KiB in
	// two streams would be 16 MiB per grain, and a server hosts many
	// grains. 256 KiB per grain is enough for the tail a user needs to
	// diagnose a restart, while a thousand grains of logs cost 256 MiB at
	// worst. maxLines is kept as a secondary bound because megabytes of
	// very short lines are not useful to read either.
	DefaultMaxBytes = 256 << 10

	// maxLineBytes truncates one line. A stray binary blob without
	// newlines must not be able to fill the ring with a single line.
	maxLineBytes = 8 << 10
)

// Line is one line of app output in a Ring.
type Line struct {
	// Seq is assigned by the ring and increases by one per line. It is
	// what a reader passes back as "sinceSeq" to get only newer lines.
	Seq uint64

	// Stream is the tag the writer was created with, normally "stdout" or
	// "stderr".
	Stream string

	// Text is the line without its trailing newline.
	Text string

	// Time is the wall clock time at which the line was complete.
	Time time.Time
}

// Ring is a bounded, concurrency-safe buffer of the most recent output of one
// grain. Both the app's stdout and stderr may be written to it from separate
// goroutines.
type Ring struct {
	mu sync.Mutex

	// lines[head:] are live; the prefix is space freed by eviction and is
	// compacted once it is a meaningful fraction of the slice.
	lines []Line
	head  int
	bytes int

	nextSeq uint64

	// partial holds the bytes of an incomplete line per stream, so that
	// stdout and stderr interleaving cannot corrupt each other's lines.
	partial map[string][]byte

	maxLines int
	maxBytes int
}

// NewRing returns an empty ring that keeps at most maxLines lines and
// DefaultMaxBytes of text. A maxLines of zero or less means DefaultMaxLines.
func NewRing(maxLines int) *Ring {
	if maxLines <= 0 {
		maxLines = DefaultMaxLines
	}
	return &Ring{
		maxLines: maxLines,
		maxBytes: DefaultMaxBytes,
		partial:  make(map[string][]byte),
	}
}

// WriterFor returns an io.Writer that files everything written to it under
// stream. The returned writer is safe to use concurrently with other writers.
func (r *Ring) WriterFor(stream string) io.Writer {
	return streamWriter{r: r, stream: stream}
}

// Write implements io.Writer, filing the bytes under "stdout".
func (r *Ring) Write(p []byte) (int, error) {
	return r.WriteStream("stdout", p)
}

// WriteStream adds p to the ring under stream. Complete lines are filed as
// they arrive; an incomplete line is buffered until its newline or until it
// grows past maxLineBytes, at which point the buffered prefix is filed as a
// line of its own. WriteStream always reports the whole write as successful:
// the ring is best-effort and must never stall the app.
func (r *Ring) WriteStream(stream string, p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	buf := append(r.partial[stream], p...)
	for {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			break
		}
		line := buf[:i]
		buf = buf[i+1:]
		// A terminal uses \r\n; the \r is not part of the text.
		if n := len(line); n > 0 && line[n-1] == '\r' {
			line = line[:n-1]
		}
		r.addLocked(stream, string(line), time.Now())
	}
	for len(buf) > maxLineBytes {
		r.addLocked(stream, string(buf[:maxLineBytes]), time.Now())
		buf = buf[maxLineBytes:]
	}
	// Copy the remainder so the ring does not retain the (possibly much
	// larger) backing array that append grew while scanning.
	rest := make([]byte, len(buf))
	copy(rest, buf)
	if len(rest) == 0 {
		delete(r.partial, stream)
	} else {
		r.partial[stream] = rest
	}
	return len(p), nil
}

// addLocked files one line and evicts old ones until the ring is within its
// bounds. The caller holds r.mu.
func (r *Ring) addLocked(stream, text string, t time.Time) {
	if len(text) > maxLineBytes {
		text = text[:maxLineBytes]
	}
	r.nextSeq++
	r.lines = append(r.lines, Line{
		Seq:    r.nextSeq,
		Stream: stream,
		Text:   text,
		Time:   t,
	})
	r.bytes += len(text)
	for len(r.lines)-r.head > r.maxLines || r.bytes > r.maxBytes {
		if r.head == len(r.lines) {
			// A single line larger than maxBytes; keep it rather than
			// looping forever.
			break
		}
		r.bytes -= len(r.lines[r.head].Text)
		r.head++
	}
	// Reclaim the evicted prefix once it is at least half the slice, so
	// eviction is amortised O(1) rather than a copy per line.
	if r.head > 0 && r.head*2 >= len(r.lines) {
		n := copy(r.lines, r.lines[r.head:])
		r.lines = r.lines[:n]
		r.head = 0
	}
}

// Lines returns the retained lines with Seq greater than since, oldest first,
// and the sequence number that the next line will get. A reader that keeps
// the returned nextSeq and passes it back gets exactly the lines added since.
func (r *Ring) Lines(since uint64) ([]Line, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Line, 0, len(r.lines)-r.head)
	for _, line := range r.lines[r.head:] {
		if line.Seq > since {
			out = append(out, line)
		}
	}
	return out, r.nextSeq
}

// Bytes returns the number of line-text bytes currently retained by the ring
// without copying the lines (M9-01).
func (r *Ring) Bytes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bytes
}

// LineCount returns the number of lines currently retained by the ring
// (M9-01).
func (r *Ring) LineCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.lines) - r.head
}

type streamWriter struct {
	r      *Ring
	stream string
}

func (w streamWriter) Write(p []byte) (int, error) {
	return w.r.WriteStream(w.stream, p)
}
