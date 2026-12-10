package mesh

import (
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"tenfour/internal/wire"
)

// Encrypted, authenticated link. Same handshake and framing as
// node/src/transport.js (see docs/ARCHITECTURE.md#transport).

const (
	maxFrame         = 16 << 20
	handshakeTimeout = 10 * time.Second
	idleTimeout      = 75 * time.Second
)

func NetworkTag(networkKey []byte) string {
	h := hmac.New(sha256.New, networkKey)
	h.Write([]byte("tenfour/net-tag"))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

type Identity struct {
	DeviceID string
	Sign     wire.KeyPair
}

type Conn struct {
	raw       net.Conn
	Initiator bool
	Peer      string
	sendAEAD  cipher.AEAD
	recvAEAD  cipher.AEAD
	sendCtr   uint64
	recvCtr   uint64
	out       chan []byte
	done      chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
}

func (c *Conn) RemoteIP() string {
	host, _, _ := net.SplitHostPort(c.raw.RemoteAddr().String())
	return strings.TrimPrefix(host, "::ffff:")
}

func readFrame(r io.Reader) ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(h[:])
	if n > maxFrame {
		return nil, errors.New("frame too large")
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return b, err
}

func writeFrame(w io.Writer, b []byte) error {
	buf := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	_, err := w.Write(buf)
	return err
}

func nonce(ctr uint64) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[4:], ctr)
	return n
}

func (c *Conn) seal(obj any) []byte {
	b := c.sendAEAD.Seal(nil, nonce(c.sendCtr), wire.Marshal(obj), nil)
	c.sendCtr++
	return b
}

func (c *Conn) open(frame []byte) (map[string]any, error) {
	pt, err := c.recvAEAD.Open(nil, nonce(c.recvCtr), frame, nil)
	c.recvCtr++
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, wire.Decode(pt, &m)
}

// Handshake runs the key exchange and mutual device authentication.
func Handshake(raw net.Conn, initiator bool, networkKey []byte, id Identity) (*Conn, error) {
	raw.SetDeadline(time.Now().Add(handshakeTimeout))
	c := &Conn{raw: raw, Initiator: initiator}
	eph := wire.NewBoxKeys()
	tag := NetworkTag(networkKey)
	var h1, h2 []byte
	var theirEph string

	if initiator {
		h1 = wire.Marshal(map[string]any{"v": 1, "net": tag, "eph": eph.Pub, "n": wire.B64(wire.Random(16))})
		if err := writeFrame(raw, h1); err != nil {
			return nil, err
		}
		var err error
		if h2, err = readFrame(raw); err != nil {
			return nil, err
		}
		var m map[string]any
		if wire.Decode(h2, &m) != nil {
			return nil, errors.New("bad handshake")
		}
		theirEph, _ = m["eph"].(string)
	} else {
		var err error
		if h1, err = readFrame(raw); err != nil {
			return nil, err
		}
		var m map[string]any
		if wire.Decode(h1, &m) != nil {
			return nil, errors.New("bad handshake")
		}
		if v, _ := m["v"].(interface{ String() string }); v == nil || v.String() != "1" || m["net"] != tag {
			return nil, errors.New("not our network")
		}
		theirEph, _ = m["eph"].(string)
		h2 = wire.Marshal(map[string]any{"eph": eph.Pub, "n": wire.B64(wire.Random(16))})
		if err := writeFrame(raw, h2); err != nil {
			return nil, err
		}
	}

	shared, err := wire.DH(eph, theirEph)
	if err != nil {
		return nil, err
	}
	th := hex.EncodeToString(wire.SHA256(append(append([]byte{}, h1...), h2...)))
	okm := wire.HKDF(shared, networkKey, "tenfour/1/"+th, 64)
	c2s, s2c := wire.NewGCM(okm[:32]), wire.NewGCM(okm[32:])
	if initiator {
		c.sendAEAD, c.recvAEAD = c2s, s2c
	} else {
		c.sendAEAD, c.recvAEAD = s2c, c2s
	}
	me, them := "R", "I"
	if initiator {
		me, them = "I", "R"
	}
	if err := writeFrame(raw, c.seal(map[string]any{"dev": id.DeviceID, "pub": id.Sign.Pub, "sig": wire.Sign(id.Sign, []byte(th+me))})); err != nil {
		return nil, err
	}
	f, err := readFrame(raw)
	if err != nil {
		return nil, err
	}
	a, err := c.open(f)
	if err != nil {
		return nil, errors.New("handshake decrypt failed (wrong network key?)")
	}
	dev, _ := a["dev"].(string)
	pub, _ := a["pub"].(string)
	sig, _ := a["sig"].(string)
	if wire.DeviceIDFor(pub) != dev || !wire.Verify(pub, []byte(th+them), sig) {
		return nil, errors.New("peer authentication failed")
	}
	c.Peer = dev
	raw.SetDeadline(time.Time{})
	c.out = make(chan []byte, 4096)
	c.done = make(chan struct{})
	return c, nil
}

// Run starts the writer and blocks in the reader until the link dies.
func (c *Conn) Run(onMsg func(map[string]any)) {
	go func() {
		for {
			select {
			case b := <-c.out:
				c.raw.SetWriteDeadline(time.Now().Add(30 * time.Second))
				if writeFrame(c.raw, b) != nil {
					c.Close()
					return
				}
			case <-c.done:
				return
			}
		}
	}()
	for {
		c.raw.SetReadDeadline(time.Now().Add(idleTimeout))
		f, err := readFrame(c.raw)
		if err != nil {
			c.Close()
			return
		}
		m, err := c.open(f)
		if err != nil {
			c.Close()
			return
		}
		onMsg(m)
	}
}

// Send queues a message. Sealing and queueing happen under one lock so the
// nonce counter matches queue order. A peer that can't keep up is
// disconnected rather than letting memory grow without bound.
func (c *Conn) Send(obj any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		return
	default:
	}
	select {
	case c.out <- c.seal(obj):
	default:
		go c.Close()
	}
}

func (c *Conn) Close() {
	c.closeOnce.Do(func() {
		if c.done != nil {
			close(c.done)
		}
		c.raw.Close()
	})
}

func (c *Conn) Done() <-chan struct{} { return c.done }
