package capnplimit

import (
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"

	"capnproto.org/go/capnp/v3"
	"capnproto.org/go/capnp/v3/rpc/transport"
	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
)

// CodecStats counts the capnp messages and payload bytes that have crossed one
// websocket codec (M9-06 R2). Bytes are the capnp message / websocket frame
// payload bytes, not the websocket header.
type CodecStats struct {
	InMessages  uint64
	OutMessages uint64
	InBytes     uint64
	OutBytes    uint64
}

// websocketCodec is websocket-capnp's codec with a size check before the
// payload buffer is allocated. websocket-capnp's Decode does
//
//	buf := make([]byte, hdr.Length)
//
// from an attacker-controlled header with no bound, so wrapping its returned
// transport.Codec cannot protect against a hostile frame (M6-06 R2).
type websocketCodec struct {
	wlock   sync.Mutex // held while writing to rwc
	rwc     io.ReadWriteCloser
	handler wsutil.ControlHandler

	// Atomic so Decode (one reader goroutine) and Stats (a caller on
	// connection teardown) never race and never take wlock.
	inMessages  atomic.Uint64
	outMessages atomic.Uint64
	inBytes     atomic.Uint64
	outBytes    atomic.Uint64
}

// NewWebsocketCodec returns a transport.Codec that sends each capnp message
// as one binary websocket frame and enforces the M6-06 limits. It is wire
// compatible with websocketcapnp.NewCodec.
func NewWebsocketCodec(rwc io.ReadWriteCloser, isServer bool) transport.Codec {
	ret := &websocketCodec{rwc: rwc}
	if isServer {
		ret.handler.State = ws.StateServerSide
	} else {
		ret.handler.State = ws.StateClientSide
	}
	ret.handler.Src = rwc
	ret.handler.Dst = rwc
	return ret
}

func (c *websocketCodec) Encode(msg *capnp.Message) error {
	c.wlock.Lock()
	defer c.wlock.Unlock()
	size, err := msg.TotalSize()
	if err != nil {
		return err
	}
	if size > MaxMessageBytes {
		return fmt.Errorf("%w: %d bytes (max %d)", ErrMessageTooLarge, size, MaxMessageBytes)
	}
	err = ws.WriteHeader(c.rwc, ws.Header{
		Fin:    true,
		OpCode: ws.OpBinary,
		Length: int64(size),
	})
	if err != nil {
		return err
	}
	n, err := msg.WriteTo(c.rwc)
	// Count the payload bytes that actually reached the socket; a message is
	// counted only when the whole encode succeeded.
	if n > 0 {
		c.outBytes.Add(uint64(n))
	}
	if err == nil {
		c.outMessages.Add(1)
	}
	return err
}

func (c *websocketCodec) Decode() (*capnp.Message, error) {
	for {
		hdr, err := ws.ReadHeader(c.rwc)
		if err != nil {
			return nil, err
		}
		switch hdr.OpCode {
		case ws.OpText:
			return nil, ErrUnexpectedText
		case ws.OpBinary:
			// Check the declared frame length before allocating the buffer.
			if hdr.Length < 0 || uint64(hdr.Length) > MaxMessageBytes {
				return nil, fmt.Errorf("%w: websocket frame of %d bytes (max %d)",
					ErrMessageTooLarge, hdr.Length, MaxMessageBytes)
			}
			buf := make([]byte, int(hdr.Length))
			if _, err := io.ReadFull(c.rwc, buf); err != nil {
				return nil, err
			}
			fr := ws.UnmaskFrameInPlace(ws.Frame{
				Header:  hdr,
				Payload: buf,
			})
			msg, err := capnp.Unmarshal(fr.Payload)
			if err != nil {
				return nil, err
			}
			if err := checkMessageSize(msg); err != nil {
				msg.Release()
				return nil, err
			}
			applyReadLimits(msg)
			// Count only a frame that decoded and passed the size/traversal
			// checks, so a rejected oversized or malformed frame never inflates
			// the success counters.
			c.inMessages.Add(1)
			c.inBytes.Add(uint64(len(buf)))
			return msg, nil
		default:
			c.wlock.Lock()
			err = c.handler.Handle(hdr)
			c.wlock.Unlock()
			if err != nil {
				return nil, err
			}
		}
	}
}

func (c *websocketCodec) Close() error {
	return c.rwc.Close()
}

// Stats returns a snapshot of the codec's cumulative message and payload-byte
// counters. Safe to call concurrently with Encode and Decode.
func (c *websocketCodec) Stats() CodecStats {
	return CodecStats{
		InMessages:  c.inMessages.Load(),
		OutMessages: c.outMessages.Load(),
		InBytes:     c.inBytes.Load(),
		OutBytes:    c.outBytes.Load(),
	}
}

// UpgradeWebsocketHTTP upgrades req to a websocket (mirroring
// websocketcapnp.UpgradeHTTP) and returns the capped codec. Unlike
// websocketcapnp.UpgradeHTTP it closes the connection on error.
func UpgradeWebsocketHTTP(up ws.HTTPUpgrader, req *http.Request, w http.ResponseWriter) (transport.Codec, error) {
	conn, bufRw, _, err := up.Upgrade(req, w)
	if err != nil {
		return nil, fmt.Errorf("error upgrading websocket connection: %w", err)
	}
	if n := bufRw.Reader.Buffered(); n > 0 {
		_ = conn.Close()
		return nil, fmt.Errorf("unsupported buffered data on hijacked connection (%d bytes)", n)
	}
	if err := bufRw.Flush(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("flushing upgraded websocket connection: %w", err)
	}
	return NewWebsocketCodec(conn, true), nil
}
