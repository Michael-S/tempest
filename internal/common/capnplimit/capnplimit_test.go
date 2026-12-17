package capnplimit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc"
	"github.com/gobwas/ws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"zenhack.net/go/tempest/capnp/util"
	"zenhack.net/go/tempest/pkg/exp/util/bytestream"
)

// memRWC is an in-memory io.ReadWriteCloser for codec tests.
type memRWC struct {
	bytes.Buffer
}

func (m *memRWC) Close() error { return nil }

// oversizeMessage builds a single-segment message larger than MaxMessageBytes.
func oversizeMessage(t *testing.T) *capnp.Message {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	_, err := capnp.NewData(seg, make([]byte, MaxMessageBytes+8))
	require.NoError(t, err)
	msg := seg.Message()
	size, err := msg.TotalSize()
	require.NoError(t, err)
	require.Greater(t, size, MaxMessageBytes)
	return msg
}

// smallMessage builds a small valid single-segment message.
func smallMessage(t *testing.T) *capnp.Message {
	t.Helper()
	_, seg := capnp.NewSingleSegmentMessage(nil)
	_, err := capnp.NewData(seg, []byte("hello"))
	require.NoError(t, err)
	return seg.Message()
}

// TestCapnpMessageLimitRejectsOversize covers M6-06 R2: a single capnp-rpc
// message over 16 MiB is refused on every path (stream encode/decode and
// websocket encode/decode), and a websocket frame that declares an oversize
// payload is refused before its buffer is allocated.
func TestCapnpMessageLimitRejectsOversize(t *testing.T) {
	t.Run("stream encode", func(t *testing.T) {
		codec := NewStreamCodec(&memRWC{})
		err := codec.Encode(oversizeMessage(t))
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrMessageTooLarge)
	})

	t.Run("stream decode", func(t *testing.T) {
		var buf bytes.Buffer
		require.NoError(t, capnp.NewEncoder(&buf).Encode(oversizeMessage(t)))
		codec := NewStreamCodec(&memRWC{Buffer: buf})
		_, err := codec.Decode()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "message too large")
	})

	t.Run("websocket encode", func(t *testing.T) {
		codec := NewWebsocketCodec(&memRWC{}, true)
		err := codec.Encode(oversizeMessage(t))
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrMessageTooLarge)
	})

	t.Run("websocket decode (declared frame too large)", func(t *testing.T) {
		var buf bytes.Buffer
		// 24 MiB declared, no payload: the codec must reject the header
		// before allocating the buffer (websocket-capnp allocated first).
		require.NoError(t, ws.WriteHeader(&buf, ws.Header{
			Fin:    true,
			OpCode: ws.OpBinary,
			Length: int64(MaxMessageBytes) + 8<<20,
		}))
		codec := NewWebsocketCodec(&memRWC{Buffer: buf}, true)
		_, err := codec.Decode()
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrMessageTooLarge)
	})
}

// TestCapnpMessageLimitAppliesTraversalLimit checks the decoded message gets
// the 64 MiB traversal limit and depth limit before a getter can read it.
func TestCapnpMessageLimitAppliesTraversalLimit(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, capnp.NewEncoder(&buf).Encode(smallMessage(t)))
	codec := NewStreamCodec(&memRWC{Buffer: buf})
	msg, err := codec.Decode()
	require.NoError(t, err)
	defer msg.Release()
	assert.Equal(t, TraverseLimit, msg.TraverseLimit)
	assert.Equal(t, DepthLimit, msg.DepthLimit)
	assert.Equal(t, uint64(64<<20), TraverseLimit)
	assert.Equal(t, uint(64), DepthLimit)
}

type countingByteStream struct {
	mu sync.Mutex
	n  int64
}

func (s *countingByteStream) Write(ctx context.Context, p util.ByteStream_write) error {
	data, err := p.Args().Data()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.n += int64(len(data))
	s.mu.Unlock()
	return nil
}

func (s *countingByteStream) Done(context.Context, util.ByteStream_done) error { return nil }

func (s *countingByteStream) ExpectSize(context.Context, util.ByteStream_expectSize) error {
	return nil
}

func (s *countingByteStream) total() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// TestCapnpMessageLimitAllowsStreaming covers the R2 Pitfall: a legitimate
// upload larger than the single-message cap still succeeds because it travels
// as a Util.ByteStream (many small write calls), not one big message.
func TestCapnpMessageLimitAllowsStreaming(t *testing.T) {
	sink := &countingByteStream{}
	srvPipe, cliPipe := net.Pipe()

	srvRPC := rpc.NewConn(NewStreamTransport(srvPipe), &rpc.Options{
		BootstrapClient: capnp.Client(util.ByteStream_ServerToClient(sink)),
	})
	defer func() { _ = srvRPC.Close() }()
	cliRPC := rpc.NewConn(NewStreamTransport(cliPipe), nil)
	defer func() { _ = cliRPC.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stream := util.ByteStream(cliRPC.Bootstrap(ctx))
	defer stream.Release()
	wc := bytestream.ToWriteCloser(ctx, stream)

	const (
		total  = 20 << 20 // 20 MiB, over the 16 MiB single-message cap
		chunk  = 256 << 10
		chunks = total / chunk
	)
	payload := bytes.Repeat([]byte("a"), chunk)
	for i := 0; i < chunks; i++ {
		n, err := wc.Write(payload)
		require.NoError(t, err)
		require.Equal(t, chunk, n)
	}
	require.NoError(t, wc.Close())

	require.Eventually(t, func() bool {
		return sink.total() == total
	}, 10*time.Second, 20*time.Millisecond,
		"the whole 20 MiB stream must arrive; got %d bytes", sink.total())
}

// TestWebsocketCodecStats covers M9-06 R2: Encode counts outgoing messages and
// payload bytes, Decode counts incoming messages and frame payload bytes, and
// a rejected oversize frame increments neither decoder success counter.
func TestWebsocketCodecStats(t *testing.T) {
	encBuf := &memRWC{}
	enc := NewWebsocketCodec(encBuf, true)

	msg1 := smallMessage(t)
	size1, err := msg1.TotalSize()
	require.NoError(t, err)
	require.NoError(t, enc.Encode(msg1))

	msg2 := smallMessage(t)
	size2, err := msg2.TotalSize()
	require.NoError(t, err)
	require.NoError(t, enc.Encode(msg2))

	encStats := enc.(*websocketCodec).Stats()
	assert.Equal(t, uint64(2), encStats.OutMessages)
	assert.Equal(t, size1+size2, encStats.OutBytes)
	assert.Zero(t, encStats.InMessages)
	assert.Zero(t, encStats.InBytes)

	// Decode the two frames back from a fresh buffer.
	decBuf := &memRWC{}
	_, err = decBuf.Write(encBuf.Bytes())
	require.NoError(t, err)
	dec := NewWebsocketCodec(decBuf, true)
	for i := 0; i < 2; i++ {
		msg, err := dec.Decode()
		require.NoError(t, err)
		msg.Release()
	}
	decStats := dec.(*websocketCodec).Stats()
	assert.Equal(t, uint64(2), decStats.InMessages)
	assert.Equal(t, size1+size2, decStats.InBytes)
	assert.Zero(t, decStats.OutMessages)
	assert.Zero(t, decStats.OutBytes)

	// A declared-oversize frame is rejected before reading or decoding and
	// must not increment the success counters.
	bad := &memRWC{}
	require.NoError(t, ws.WriteHeader(bad, ws.Header{
		Fin:    true,
		OpCode: ws.OpBinary,
		Length: int64(MaxMessageBytes) + 8<<20,
	}))
	badCodec := NewWebsocketCodec(bad, true)
	_, err = badCodec.Decode()
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrMessageTooLarge)
	badStats := badCodec.(*websocketCodec).Stats()
	assert.Zero(t, badStats.InMessages)
	assert.Zero(t, badStats.InBytes)
}

// Confirm the package's error values are distinct and the sentinel is wrapped
// rather than replaced by the websocket header check.
func TestOversizeErrorIsWrapped(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, ws.WriteHeader(&buf, ws.Header{
		Fin:    true,
		OpCode: ws.OpBinary,
		Length: 1 << 30, // 1 GiB declared, header only
	}))
	_, err := NewWebsocketCodec(&memRWC{Buffer: buf}, true).Decode()
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrMessageTooLarge))
	// Reaching here at all means Decode did not attempt to allocate 1 GiB;
	// the frame is checked before make([]byte, length).
	assert.NotEqual(t, io.EOF, err)
}
