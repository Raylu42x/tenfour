package mesh

import (
	"crypto/ed25519"
	"crypto/pbkdf2"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"tenfour/internal/store"
	"tenfour/internal/wire"
)

// Code card.
//
// The network key and every device key live on devices, so a stolen laptop
// or a hacked VPS has them. The code card is the one secret that lives on NO
// device: 12 random one-time codes, written down and kept somewhere safe.
// Each code is stretched into its own Ed25519 key; devices only ever see the
// public halves (in an "admincard" entry), which can't be turned back into
// codes.
//
// Once a network has a card, an invite or a removal counts only if it is
// signed by one unused code of the current card. Each code works once. A new
// card needs 3 unused codes of the old one.
//
// Devices that were members when a card was made are listed in it ("keep")
// and stay members. Everyone else needs a card-signed invite, whatever the
// entry's timestamp says, so a stolen device can't backdate an unsigned one.

const CardSize = 12
const CardRotateCodes = 3

// AdminIterations is the PBKDF2-SHA256 work factor per code (tests lower it).
var AdminIterations = 600_000

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

func newCode() string {
	b := wire.Random(10)
	var s strings.Builder
	for i, x := range b {
		if i == 5 {
			s.WriteByte('-')
		}
		s.WriteByte(crockford[int(x)%32])
	}
	return s.String()
}

// NormalizeCode accepts what people type: any case, dashes or spaces,
// O for 0, I or L for 1.
func NormalizeCode(c string) string {
	var s strings.Builder
	for _, r := range strings.ToUpper(c) {
		switch {
		case r == 'O':
			s.WriteRune('0')
		case r == 'I' || r == 'L':
			s.WriteRune('1')
		case strings.ContainsRune(crockford, r):
			s.WriteRune(r)
		}
	}
	return s.String()
}

func cardKey(code, genesis, card string, i int) (wire.KeyPair, error) {
	norm := NormalizeCode(code)
	if len(norm) != 10 {
		return wire.KeyPair{}, errors.New("a card code has 10 letters and digits")
	}
	salt := fmt.Sprintf("tenfour/card/%s/%s/%d", genesis, card, i)
	seed, err := pbkdf2.Key(sha256.New, norm, []byte(salt), AdminIterations, ed25519.SeedSize)
	if err != nil {
		return wire.KeyPair{}, err
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return wire.KeyPair{Pub: wire.B64(priv.Public().(ed25519.PublicKey)), Priv: wire.B64(seed)}, nil
}

func adminMsg(kind, genesis string, fields map[string]any) []byte {
	m := map[string]any{"t": "tenfour/admin/" + kind, "g": genesis}
	for k, v := range fields {
		m[k] = v
	}
	return wire.Canonical(m)
}

func inviteAdminMsg(genesis, card string, i int, b map[string]any) []byte {
	s := func(k string) string { v, _ := b[k].(string); return v }
	return adminMsg("invite", genesis, map[string]any{"card": card, "i": strconv.Itoa(i), "kind": s("kind"),
		"role": s("role"), "accountName": s("accountName"), "tokenHash": s("tokenHash"), "for": s("for")})
}

func revokeAdminMsg(genesis, card string, i int, device string) []byte {
	return adminMsg("revoke", genesis, map[string]any{"card": card, "i": strconv.Itoa(i), "device": device})
}

func cardAdminMsg(genesis, card string, pubs, keep []any) []byte {
	return adminMsg("card", genesis, map[string]any{"card": card, "pubs": pubs, "keep": keep})
}

// cardState is the replayed card chain.
type cardState struct {
	card       string
	pubs       []string
	used       map[int]bool
	keep       map[string]bool
	authorized map[string]bool // invite/revoke entry ids signed by a valid code
}

func (c *cardState) free() []int {
	var out []int
	for i := range c.pubs {
		if !c.used[i] {
			out = append(out, i)
		}
	}
	return out
}

func adminField(b map[string]any) (card string, i int, sig string, ok bool) {
	a, _ := b["admin"].(map[string]any)
	if a == nil {
		return "", 0, "", false
	}
	card, _ = a["card"].(string)
	sig, _ = a["sig"].(string)
	i64 := store.Entry(a).Int("i")
	return card, int(i64), sig, card != "" && sig != ""
}

// replayCards walks card, invite and removal entries in (ts, id) order:
// which card is current, which of its codes are spent, and which entries
// carry a valid, first use of a code.
func replayCards(st *store.Store, genesisAuthor, genesis string) *cardState {
	cs := &cardState{used: map[int]bool{}, keep: map[string]bool{}, authorized: map[string]bool{}}
	var list []store.Entry
	for _, e := range st.All() {
		if t := e.Type(); !e.Withheld() && (t == "admincard" || t == "invite" || t == "revoke") {
			list = append(list, e)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Int("ts") != list[j].Int("ts") {
			return list[i].Int("ts") < list[j].Int("ts")
		}
		return list[i].ID() < list[j].ID()
	})
	use := func(card string, i int, sig string, msg []byte) bool {
		if card != cs.card || i < 0 || i >= len(cs.pubs) || cs.used[i] || !wire.Verify(cs.pubs[i], msg, sig) {
			return false
		}
		cs.used[i] = true
		return true
	}
	for _, e := range list {
		b := e.Body()
		switch e.Type() {
		case "admincard":
			card, _ := b["card"].(string)
			pubs, _ := b["pubs"].([]any)
			keep, _ := b["keep"].([]any)
			if card == "" || len(pubs) != CardSize {
				continue
			}
			msg := cardAdminMsg(genesis, card, pubs, keep)
			if cs.card == "" {
				if e.Author() != genesisAuthor {
					continue
				}
			} else {
				sigs, _ := b["sigs"].(map[string]any)
				var good []int
				for k, v := range sigs {
					i, err := strconv.Atoi(k)
					s, _ := v.(string)
					if err == nil && i >= 0 && i < len(cs.pubs) && !cs.used[i] && wire.Verify(cs.pubs[i], msg, s) {
						good = append(good, i)
					}
				}
				if len(good) < CardRotateCodes {
					continue
				}
				for _, i := range good {
					cs.used[i] = true
				}
			}
			cs.card, cs.pubs, cs.used, cs.keep = card, nil, map[int]bool{}, map[string]bool{}
			for _, p := range pubs {
				s, _ := p.(string)
				cs.pubs = append(cs.pubs, s)
			}
			for _, k := range keep {
				if s, ok := k.(string); ok {
					cs.keep[s] = true
				}
			}
		case "invite":
			if card, i, sig, ok := adminField(b); ok && use(card, i, sig, inviteAdminMsg(genesis, card, i, b)) {
				cs.authorized[e.ID()] = true
			}
		case "revoke":
			dev, _ := b["device"].(string)
			if card, i, sig, ok := adminField(b); ok && use(card, i, sig, revokeAdminMsg(genesis, card, i, dev)) {
				cs.authorized[e.ID()] = true
			}
		}
	}
	return cs
}
