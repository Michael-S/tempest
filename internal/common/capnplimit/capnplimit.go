// Package capnplimit enforces resource limits on Cap'n Proto RPC connections
// (M6-06 R2). go-capnp v3.1.0-alpha.2 has no rpc.Options.MessageLimits field,
// so the limits are applied at the transport codec layer instead: every
// encoded or decoded message is capped at MaxMessageBytes, and every decoded
// message gets TraverseLimit/DepthLimit before the caller reads from it.
//
// Streaming (Util.ByteStream, putStreaming/getStreaming, spk installs) is not
// affected: it carries the payload as many small write call messages, each of
// which is far below MaxMessageBytes, rather than as one big message.
package capnplimit

import (
	"errors"
	"fmt"
	"io"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc/transport"
)

const (
	// MaxMessageBytes caps a single Cap'n Proto RPC message in either
	// direction (16 MiB). A legitimate large upload uses a byte stream, not
	// one message.
	MaxMessageBytes uint64 = 16 << 20

	// TraverseLimit caps the total bytes read while traversing a decoded
	// message (64 MiB), the same default go-capnp uses, set explicitly here
	// so the policy lives in one place.
	TraverseLimit uint64 = 64 << 20

	// DepthLimit caps nesting of pointers in a decoded message (64).
	DepthLimit uint = 64
)

// ErrMessageTooLarge is returned when a message (or websocket frame) exceeds
// MaxMessageBytes. The connection is not expected to recover from it: the RPC
// layer closes the connection with an abort/protocol error.
var ErrMessageTooLarge = errors.New("capnp message too large")

// ErrUnexpectedText mirrors websocket-capnp's error for a text frame on a
// binary capnp-rpc websocket.
var ErrUnexpectedText = errors.New("unexpected websocket text frame (expected binary only)")

// checkMessageSize reports whether msg fits under MaxMessageBytes.
func checkMessageSize(msg *capnp.Message) error {
	size, err := msg.TotalSize()
	if err != nil {
		return err
	}
	if size > MaxMessageBytes {
		return fmt.Errorf("%w: %d bytes (max %d)", ErrMessageTooLarge, size, MaxMessageBytes)
	}
	return nil
}

// applyReadLimits sets the traversal and depth limits on a decoded message
// before any getter can read from it. Both fields must be set before the
// message's read limit is initialised (the first read).
func applyReadLimits(msg *capnp.Message) {
	msg.TraverseLimit = TraverseLimit
	msg.DepthLimit = DepthLimit
}

// streamCodec is the unlimited-by-default stream codec replaced by a capped
// one: capnp.Decoder.MaxMessageSize enforces the size before the payload is
// allocated, and Encode checks the outgoing message before writing it.
type streamCodec struct {
	decoder *capnp.Decoder
	encoder *capnp.Encoder
	closer  io.Closer
}

// NewStreamCodec returns a transport.Codec for a byte stream with the
// M6-06 limits. It is the codec behind NewStreamTransport.
func NewStreamCodec(rwc io.ReadWriteCloser) transport.Codec {
	dec := capnp.NewDecoder(rwc)
	dec.MaxMessageSize = MaxMessageBytes
	return &streamCodec{
		decoder: dec,
		encoder: capnp.NewEncoder(rwc),
		closer:  rwc,
	}
}

func (c *streamCodec) Decode() (*capnp.Message, error) {
	msg, err := c.decoder.Decode()
	if err != nil {
		return nil, err
	}
	if err := checkMessageSize(msg); err != nil {
		msg.Release()
		return nil, err
	}
	applyReadLimits(msg)
	return msg, nil
}

func (c *streamCodec) Encode(msg *capnp.Message) error {
	if err := checkMessageSize(msg); err != nil {
		return err
	}
	return c.encoder.Encode(msg)
}

func (c *streamCodec) Close() error {
	return c.closer.Close()
}

// NewStreamTransport returns a transport over rwc (for example the grain's
// supervisor socket) with the M6-06 message and traversal limits applied in
// both directions.
func NewStreamTransport(rwc io.ReadWriteCloser) transport.Transport {
	return transport.New(NewStreamCodec(rwc))
}
