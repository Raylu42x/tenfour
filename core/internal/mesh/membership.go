package mesh

import (
	"sort"

	"tenfour/internal/store"
	"tenfour/internal/wire"
)

// Membership is derived, never stored: every device replays the same signed
// membership entries with the same rules and gets the same answer.
// Mirrors node/src/membership.js.

var membershipTypes = map[string]bool{"genesis": true, "join": true, "invite": true, "revoke": true, "admincard": true}

type Account struct {
	ID      string
	Name    string
	Role    string
	Devices []string
}

type Device struct {
	ID, Name, Account, Sign, Box string
	Revoked                      bool
}

type invite struct {
	kind, role, accountName, tokenHash, account string
	expires                                     int64
	used, signed                                bool
}

type Membership struct {
	Accounts map[string]*Account
	Devices  map[string]*Device
	order    []string // account ids in creation order
	// Card is the code card state (card.go); Card.card == "" means none yet.
	Card *cardState
}

func (m *Membership) HasCard() bool { return m.Card != nil && m.Card.card != "" }

func (m *Membership) isRelay(dev string) bool {
	d, ok := m.Devices[dev]
	if !ok {
		return false
	}
	a, ok := m.Accounts[d.Account]
	return ok && a.Role == "relay"
}

func (m *Membership) IsActive(dev string) bool {
	d, ok := m.Devices[dev]
	return ok && !d.Revoked
}
func (m *Membership) AccountOf(dev string) string {
	if d, ok := m.Devices[dev]; ok {
		return d.Account
	}
	return ""
}
func (m *Membership) ActiveDevicesOf(acct string) []*Device {
	var out []*Device
	if a, ok := m.Accounts[acct]; ok {
		for _, d := range a.Devices {
			if m.IsActive(d) {
				out = append(out, m.Devices[d])
			}
		}
	}
	return out
}
func (m *Membership) AccountList() []*Account {
	out := make([]*Account, 0, len(m.order))
	for _, id := range m.order {
		out = append(out, m.Accounts[id])
	}
	return out
}

func deviceRec(e store.Entry, account string) *Device {
	sign, box := e.Keys()
	name := e.BodyStr("deviceName")
	if name == "" {
		name = e.Author()[:6]
	}
	return &Device{ID: e.Author(), Name: name, Account: account, Sign: sign, Box: box}
}

func ComputeMembership(st *store.Store, genesisID string) *Membership {
	m := &Membership{Accounts: map[string]*Account{}, Devices: map[string]*Device{}}
	addAccount := func(a *Account) { m.Accounts[a.ID] = a; m.order = append(m.order, a.ID) }
	invites := map[string]*invite{}

	if g, ok := st.ByID(genesisID); ok && !g.Withheld() && g.Type() == "genesis" && g.Seq() == 1 {
		addAccount(&Account{ID: g.ID(), Name: g.BodyStr("accountName"), Role: "admin", Devices: []string{g.Author()}})
		m.Devices[g.Author()] = deviceRec(g, g.ID())
		m.Card = replayCards(st, g.Author(), genesisID)
	} else {
		m.Card = &cardState{}
	}
	carded := m.HasCard()

	var todo []store.Entry
	for _, e := range st.All() {
		if !e.Withheld() && membershipTypes[e.Type()] && e.Type() != "genesis" && e.Type() != "admincard" {
			todo = append(todo, e)
		}
	}
	sort.Slice(todo, func(i, j int) bool {
		a, b := todo[i], todo[j]
		if a.Int("ts") != b.Int("ts") {
			return a.Int("ts") < b.Int("ts")
		}
		return a.ID() < b.ID()
	})

	apply := func(e store.Entry) bool {
		b := e.Body()
		str := func(k string) string { s, _ := b[k].(string); return s }
		switch e.Type() {
		case "invite":
			if !m.IsActive(e.Author()) {
				return false
			}
			acct := m.Devices[e.Author()].Account
			signed := carded && m.Card.authorized[e.ID()]
			if !signed && (str("kind") == "account" && m.Accounts[acct].Role != "admin" || m.isRelay(e.Author())) {
				return true // with a card code anyone may invite; without, only the old rules
			}
			role := "member"
			if r := str("role"); r == "admin" || r == "relay" || r == "sender" {
				role = r // relay: carries, never reads or writes; sender: writes, never reads
			}
			if f := str("for"); signed && str("kind") == "device" && m.Accounts[f] != nil {
				acct = f // card-signed invite for another account's new device
			}
			invites[e.ID()] = &invite{kind: str("kind"), role: role, accountName: str("accountName"), tokenHash: str("tokenHash"),
				account: acct, expires: store.Entry(b).Int("expires"),
				signed: signed}
			return true
		case "join":
			if e.Seq() != 1 {
				return true
			}
			inv, ok := invites[str("invite")]
			if !ok {
				return false
			}
			if carded && !inv.signed && !m.Card.keep[e.Author()] {
				return true // no card code behind this invite
			}
			if inv.used || wire.B64(wire.SHA256([]byte(str("token")))) != inv.tokenHash || (inv.expires != 0 && e.Int("ts") > inv.expires) {
				return true
			}
			inv.used = true
			acct := inv.account
			if inv.kind == "account" {
				acct = e.ID()
				name := str("accountName")
				if name == "" {
					name = inv.accountName
				}
				if name == "" {
					name = "account"
				}
				addAccount(&Account{ID: acct, Name: name, Role: inv.role})
			}
			m.Accounts[acct].Devices = append(m.Accounts[acct].Devices, e.Author())
			m.Devices[e.Author()] = deviceRec(e, acct)
			return true
		case "revoke":
			if !m.IsActive(e.Author()) {
				return false
			}
			t, ok := m.Devices[str("device")]
			if !ok {
				return false
			}
			by := m.Devices[e.Author()].Account
			switch {
			case carded:
				if m.Card.authorized[e.ID()] {
					t.Revoked = true
				}
			case m.isRelay(e.Author()):
			case by == t.Account || m.Accounts[by].Role == "admin":
				t.Revoked = true
			}
			return true
		}
		return true
	}

	for progress := true; progress && len(todo) > 0; {
		progress = false
		rest := todo[:0]
		for _, e := range todo {
			if apply(e) {
				progress = true
			} else {
				rest = append(rest, e)
			}
		}
		todo = rest
	}
	return m
}

// ShareMode: what may we hand this peer? "full", "stub" or "none".
func ShareMode(e store.Entry, peer string, m *Membership) string {
	if !e.Withheld() && membershipTypes[e.Type()] {
		return "full"
	}
	if !m.IsActive(peer) {
		return "none"
	}
	if e.Withheld() {
		return "stub"
	}
	if !e.HasAudience() || e.Str("carry") != "audience" {
		return "full"
	}
	acct := m.AccountOf(peer)
	for _, a := range e.Audience() {
		if a == acct {
			return "full"
		}
	}
	return "stub"
}
