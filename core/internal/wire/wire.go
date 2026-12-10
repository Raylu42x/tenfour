// Package wire holds everything that must be byte-for-byte identical on every
// tenfour implementation: canonical JSON, base64url, and the cryptography.
// It matches node/src/crypto.js exactly, so Go and Node nodes interoperate.
package wire

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
)

var enc = base64.RawURLEncoding

func B64(b []byte) string { return enc.EncodeToString(b) }
func UnB64(s string) []byte {
	b, err := enc.DecodeString(s)
	if err != nil {
		return nil
	}
	return b
}
func SHA256(b []byte) []byte { h := sha256.Sum256(b); return h[:] }
func Random(n int) []byte {
	b := make([]byte, n)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		panic(err)
	}
	return b
}

// Decode parses JSON keeping numbers exact (json.Number), as canonical
// encoding must reproduce them byte for byte.
func Decode(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	return d.Decode(v)
}

// Marshal encodes without HTML escaping (content is never put in HTML raw).
func Marshal(v any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		panic(err)
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}

// Canonical matches JS canonical(): sorted keys, JSON.stringify string rules.
func Canonical(v any) []byte {
	var b bytes.Buffer
	writeCanon(&b, v)
	return b.Bytes()
}

func writeCanon(b *bytes.Buffer, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		b.WriteString(x.String())
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case float64:
		b.WriteString(strconv.FormatFloat(x, 'f', -1, 64))
	case string:
		writeString(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeCanon(b, e)
		}
		b.WriteByte(']')
	case []string:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, e)
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, k)
			b.WriteByte(':')
			writeCanon(b, x[k])
		}
		b.WriteByte('}')
	default:
		// Structs etc: round-trip through JSON into generic values.
		var g any
		if err := Decode(Marshal(x), &g); err != nil {
			panic(err)
		}
		writeCanon(b, g)
	}
}

const hexd = "0123456789abcdef"

func writeString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hexd[r>>4])
				b.WriteByte(hexd[r&15])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// KeyPair holds raw keys as base64url, the same as JWK x / d in Node.
type KeyPair struct {
	Pub  string `json:"pub"`
	Priv string `json:"priv"`
}

func NewSignKeys() KeyPair {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	return KeyPair{B64(pub), B64(priv.Seed())}
}

func NewBoxKeys() KeyPair {
	k, _ := ecdh.X25519().GenerateKey(rand.Reader)
	return KeyPair{B64(k.PublicKey().Bytes()), B64(k.Bytes())}
}

func Sign(k KeyPair, data []byte) string {
	return B64(ed25519.Sign(ed25519.NewKeyFromSeed(UnB64(k.Priv)), data))
}

func Verify(pub string, data []byte, sig string) bool {
	p, s := UnB64(pub), UnB64(sig)
	if len(p) != ed25519.PublicKeySize || len(s) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(p, data, s)
}

func DeviceIDFor(signPub string) string { return B64(SHA256(UnB64(signPub)))[:22] }

func DH(mine KeyPair, theirPub string) ([]byte, error) {
	priv, err := ecdh.X25519().NewPrivateKey(UnB64(mine.Priv))
	if err != nil {
		return nil, err
	}
	pub, err := ecdh.X25519().NewPublicKey(UnB64(theirPub))
	if err != nil {
		return nil, err
	}
	return priv.ECDH(pub)
}

func HKDF(ikm, salt []byte, info string, n int) []byte {
	out, err := hkdf.Key(sha256.New, ikm, salt, info, n)
	if err != nil {
		panic(err)
	}
	return out
}

func gcm(key []byte) cipher.AEAD {
	blk, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	a, _ := cipher.NewGCM(blk)
	return a
}

// AEADSeal returns iv(12) | ciphertext | tag(16), like the Node version.
func AEADSeal(key, pt []byte) []byte {
	iv := Random(12)
	return append(iv, gcm(key).Seal(nil, iv, pt, nil)...)
}

func AEADOpen(key, box []byte) ([]byte, error) {
	if len(box) < 28 {
		return nil, errors.New("ciphertext too short")
	}
	return gcm(key).Open(nil, box[:12], box[12:], nil)
}

func NewGCM(key []byte) cipher.AEAD { return gcm(key) }

type Recipient struct{ ID, Box string }

// SealFor encrypts obj once and wraps the content key for each recipient device.
func SealFor(recips []Recipient, obj any) map[string]any {
	ck := Random(32)
	eph := NewBoxKeys()
	keys := map[string]any{}
	for _, r := range recips {
		shared, err := DH(eph, r.Box)
		if err != nil {
			continue
		}
		wk := HKDF(shared, UnB64(eph.Pub), "tenfour/wrap/"+r.ID, 32)
		keys[r.ID] = B64(AEADSeal(wk, ck))
	}
	return map[string]any{"eph": eph.Pub, "keys": keys, "data": B64(AEADSeal(ck, Marshal(obj)))}
}

func OpenSealed(id string, box KeyPair, sealed map[string]any) (map[string]any, error) {
	keys, _ := sealed["keys"].(map[string]any)
	wrapped, _ := keys[id].(string)
	eph, _ := sealed["eph"].(string)
	data, _ := sealed["data"].(string)
	if wrapped == "" {
		return nil, errors.New("not a recipient")
	}
	shared, err := DH(box, eph)
	if err != nil {
		return nil, err
	}
	ck, err := AEADOpen(HKDF(shared, UnB64(eph), "tenfour/wrap/"+id, 32), UnB64(wrapped))
	if err != nil {
		return nil, err
	}
	pt, err := AEADOpen(ck, UnB64(data))
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := Decode(pt, &out); err != nil {
		return nil, fmt.Errorf("bad content: %w", err)
	}
	return out, nil
}
