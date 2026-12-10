// Package mesh is a tenfour node: it stores, verifies, relays and alarms.
// Every device runs one; there is no server. Behaviour mirrors node/src/node.js
// and the wire format is identical, so Go and Node nodes can share a mesh.
package mesh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"tenfour/internal/store"
	"tenfour/internal/wire"
)

var Levels = []string{"none", "received", "shown", "read", "10-4"}
var Priorities = []string{"low", "normal", "high", "critical"}

// presenceEvery: how often each device says it's alive. Copied into each
// node when it opens; tests shrink it.
var presenceEvery = 15 * time.Second

const (
	maxEntryBytes = 64 * 1024
	resyncEvery   = 60 * time.Second
)

func levelIndex(l string) int {
	for i, x := range Levels {
		if x == l {
			return i
		}
	}
	return -1
}

type IdentityFile struct {
	DeviceID       string       `json:"deviceId"`
	DeviceName     string       `json:"deviceName"`
	Sign           wire.KeyPair `json:"sign"`
	Box            wire.KeyPair `json:"box"`
	NetworkKey     string       `json:"networkKey"`
	NetworkGenesis string       `json:"networkGenesis"`
}

type Config struct {
	Port    int `json:"port"`
	WebPort int `json:"webPort"`
	// EmergencyPort serves the emergency page on 127.0.0.1 (for Funnel). Default 47481.
	EmergencyPort int      `json:"emergencyPort,omitempty"`
	Peers         []string `json:"peers"`
	PublicAddr    string   `json:"publicAddr,omitempty"`
	Discovery     *bool    `json:"discovery,omitempty"`
	Alarm         *bool    `json:"alarm,omitempty"`  // legacy: false == ringer "none"
	Ringer        string   `json:"ringer,omitempty"` // builtin | app | none
	OnAlert       string   `json:"onAlert,omitempty"`

	// Guards (see guard.go). 0 means the default; -1 turns it off.
	EscalateMinutes int      `json:"escalateMinutes,omitempty"` // critical unread after this (default 5), high after 3x
	WatchdogMinutes int      `json:"watchdogMinutes,omitempty"` // watched device silent this long (default 30)
	Watch           []string `json:"watch,omitempty"`           // device names to watch; "all"; default: Linux devices
	Webhook         string   `json:"webhook,omitempty"`         // ntfy-style URL for notices (e.g. https://ntfy.sh/topic)
	WebhookText     bool     `json:"webhookText,omitempty"`     // let alert titles leave the network in webhook calls
	MaxLogMB        int      `json:"maxLogMB,omitempty"`        // log size that triggers early pruning (default 50)
}

func (c *Config) RingerMode() string {
	if c.Ringer != "" {
		return c.Ringer
	}
	if c.Alarm != nil && !*c.Alarm {
		return "none"
	}
	return "builtin"
}

type Options struct {
	Log       func(string)
	Discovery bool
	Ringer    string // overrides config when set
	WebURL    string
	Version   string // reported to other devices in presence
}

type Node struct {
	mu            sync.Mutex
	dir           string
	ID            IdentityFile
	Config        Config
	netKey        []byte
	Me            string
	st            *store.Store
	mem           *Membership
	conns         map[string]*Conn
	dialing       map[string]bool
	lastDial      map[string]time.Time
	pending       map[string][]store.Entry
	presence      map[string]map[string]any
	receipts      map[string]map[string]int
	emg           emergencyState
	emgTitles     map[string][2]string
	decrypted     map[string]map[string]any
	lastRing      map[string]time.Time
	subs          map[chan struct{}]bool
	opts          Options
	started       bool
	stopped       bool
	ln            net.Listener
	cancel        context.CancelFunc
	BoundPort     int
	appClients    int
	appLastSeen   time.Time
	g             guardState
	presenceEvery time.Duration
	OnRing        func(alertID string, content map[string]any, repeat bool) // for tests
	OnNotice      func(nt Notice, local, web bool)                          // for tests
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return wire.Decode(b, v)
}

func writeJSONAtomic(path string, v any, mode os.FileMode) error {
	tmp := path + ".tmp"
	b, _ := json.MarshalIndent(v, "", "  ")
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func signingBytes(e store.Entry) []byte {
	c := make(map[string]any, len(e))
	for k, v := range e {
		if k != "id" && k != "sig" {
			c[k] = v
		}
	}
	return wire.Canonical(c)
}

func entryID(e store.Entry) string {
	c := make(map[string]any, len(e))
	for k, v := range e {
		if k != "id" {
			c[k] = v
		}
	}
	return wire.B64(wire.SHA256(wire.Canonical(c)))
}

func nowMs() int64 { return time.Now().UnixMilli() }

func Open(dir string, opts Options) (*Node, error) {
	n := &Node{dir: dir, opts: opts, conns: map[string]*Conn{}, dialing: map[string]bool{}, lastDial: map[string]time.Time{},
		pending: map[string][]store.Entry{}, presence: map[string]map[string]any{}, receipts: map[string]map[string]int{}, emgTitles: map[string][2]string{},
		decrypted: map[string]map[string]any{}, lastRing: map[string]time.Time{}, subs: map[chan struct{}]bool{}, g: newGuardState(), presenceEvery: presenceEvery}
	if n.opts.Log == nil {
		n.opts.Log = func(s string) { fmt.Println(time.Now().Format(time.RFC3339), s) }
	}
	if err := readJSON(filepath.Join(dir, "identity.json"), &n.ID); err != nil {
		return nil, fmt.Errorf("no identity in %s: run \"tenfour init\" or \"tenfour join\" first", dir)
	}
	n.Config = Config{Port: 47474, WebPort: 47480}
	_ = readJSON(filepath.Join(dir, "config.json"), &n.Config)
	if n.Config.Port == 0 && !portExplicitZero(dir) {
		n.Config.Port = 47474
	}
	if n.Config.WebPort == 0 {
		n.Config.WebPort = 47480
	}
	n.netKey = wire.UnB64(n.ID.NetworkKey)
	n.Me = n.ID.DeviceID
	st, err := store.Open(dir)
	if err != nil {
		return nil, err
	}
	n.st = st
	_ = readJSON(filepath.Join(dir, "presence.json"), &n.presence)
	for _, e := range st.All() {
		if e.Type() == "receipt" {
			n.indexReceipt(e)
		}
	}
	n.mem = ComputeMembership(st, n.ID.NetworkGenesis)
	n.loadEmergency()
	return n, nil
}

// "port": 0 in config means "pick any free port" (used by tests).
func portExplicitZero(dir string) bool {
	var raw map[string]any
	if readJSON(filepath.Join(dir, "config.json"), &raw) != nil {
		return false
	}
	v, ok := raw["port"]
	return ok && fmt.Sprint(v) == "0"
}

func (n *Node) SaveConfig() error {
	return writeJSONAtomic(filepath.Join(n.dir, "config.json"), n.Config, 0o644)
}

func (n *Node) logf(f string, a ...any) { n.opts.Log(fmt.Sprintf(f, a...)) }

// ---------- creating / joining ----------

func newFirstEntry(typ string, sign, box wire.KeyPair, body map[string]any) store.Entry {
	body["keys"] = map[string]any{"sign": sign.Pub, "box": box.Pub}
	e := store.Entry{"v": int64(1), "author": wire.DeviceIDFor(sign.Pub), "seq": int64(1), "prev": nil, "ts": nowMs(),
		"type": typ, "audience": nil, "carry": "any", "expires": nil, "body": body}
	e["sig"] = wire.Sign(sign, signingBytes(e))
	e["id"] = entryID(e)
	return e
}

func Init(dir, account, device string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "identity.json")); err == nil {
		return fmt.Errorf("%s already has an identity", dir)
	}
	sign, box := wire.NewSignKeys(), wire.NewBoxKeys()
	e := newFirstEntry("genesis", sign, box, map[string]any{"accountName": account, "deviceName": device})
	if err := writeJSONAtomic(filepath.Join(dir, "identity.json"), IdentityFile{e.Author(), device, sign, box, wire.B64(wire.Random(32)), e.ID()}, 0o600); err != nil {
		return err
	}
	st, err := store.Open(dir)
	if err != nil {
		return err
	}
	st.Append(e)
	return nil
}

type Invite struct {
	K string   `json:"k"`
	G string   `json:"g"`
	I string   `json:"i"`
	T string   `json:"t"`
	P []string `json:"p"`
}

func EncodeInvite(inv Invite) string { return "tenfour1." + wire.B64(wire.Marshal(inv)) }
func DecodeInvite(code string) (Invite, error) {
	var inv Invite
	code = strings.TrimSpace(code)
	if !strings.HasPrefix(code, "tenfour1.") {
		return inv, errors.New("not a tenfour invite code")
	}
	if err := json.Unmarshal(wire.UnB64(code[9:]), &inv); err != nil || inv.K == "" || inv.G == "" || inv.I == "" || inv.T == "" {
		return inv, errors.New("invite code is incomplete")
	}
	return inv, nil
}

func Join(dir, code, device, account string) error {
	inv, err := DecodeInvite(code)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "identity.json")); err == nil {
		return fmt.Errorf("%s already has an identity", dir)
	}
	sign, box := wire.NewSignKeys(), wire.NewBoxKeys()
	body := map[string]any{"invite": inv.I, "token": inv.T, "deviceName": device}
	if account != "" {
		body["accountName"] = account
	}
	e := newFirstEntry("join", sign, box, body)
	if err := writeJSONAtomic(filepath.Join(dir, "identity.json"), IdentityFile{e.Author(), device, sign, box, inv.K, inv.G}, 0o600); err != nil {
		return err
	}
	cfg := Config{Port: 47474, WebPort: 47480, Peers: inv.P}
	if err := writeJSONAtomic(filepath.Join(dir, "config.json"), cfg, 0o644); err != nil {
		return err
	}
	st, err := store.Open(dir)
	if err != nil {
		return err
	}
	st.Append(e)
	return nil
}

// ---------- writing to my own log (caller holds n.mu) ----------

func (n *Node) appendLocked(typ string, body map[string]any, audience []string, carry string, expires int64) (store.Entry, error) {
	return n.appendAsLocked(n.Me, n.ID.Sign, typ, body, audience, carry, expires)
}

// appendAsLocked writes to the log of `me` (this device, or the emergency
// sender this node hosts while it is unlocked).
func (n *Node) appendAsLocked(me string, sign wire.KeyPair, typ string, body map[string]any, audience []string, carry string, expires int64) (store.Entry, error) {
	return n.appendAtLocked(nowMs(), me, sign, typ, body, audience, carry, expires)
}

func (n *Node) appendAtLocked(ts int64, me string, sign wire.KeyPair, typ string, body map[string]any, audience []string, carry string, expires int64) (store.Entry, error) {
	e := store.Entry{"v": int64(1), "author": me, "seq": int64(1), "prev": nil, "ts": ts, "type": typ,
		"audience": nil, "carry": carry, "expires": nil, "body": body}
	if last, ok := n.st.Last(me); ok {
		e["seq"] = last.Seq() + 1
		e["prev"] = last.ID()
	}
	if audience != nil {
		arr := make([]any, len(audience))
		for i, a := range audience {
			arr[i] = a
		}
		e["audience"] = arr
	}
	if expires != 0 {
		e["expires"] = expires
	}
	e["sig"] = wire.Sign(sign, signingBytes(e))
	e["id"] = entryID(e)
	// Round-trip through JSON so the in-memory form equals what peers parse.
	var norm store.Entry
	_ = wire.Decode(wire.Marshal(e), &norm)
	if !n.acceptLocked(norm, nil) {
		return nil, errors.New("failed to store own entry")
	}
	return norm, nil
}

func (n *Node) MyAccount() string { return n.mem.AccountOf(n.Me) }

// CardCode is one code from the code card: its number (1-12 as printed)
// and what's written next to it.
type CardCode struct {
	N    int    `json:"n"`
	Code string `json:"code"`
}

// InviteOpts: Code authorizes the invite once the network has a card.
// ForAccount (an account id or name) puts a "device" invite into another
// account, e.g. inviting a new Mac for alice while typing on the VPS.
type InviteOpts struct {
	Code       CardCode
	ForAccount string
}

// cardSign signs msg with one unused code of the current card. Returns nil
// when the network has no card yet. The code is never stored.
func (n *Node) cardSign(c CardCode, msg func(card string, i int) []byte) (map[string]any, error) {
	cs := n.mem.Card
	if !n.mem.HasCard() {
		return nil, nil
	}
	if c.Code == "" {
		return nil, fmt.Errorf("card code required (code #%d)", n.askCodeLocked())
	}
	i := c.N - 1
	if i < 0 || i >= len(cs.pubs) {
		return nil, fmt.Errorf("the card has codes 1 to %d", len(cs.pubs))
	}
	if cs.used[i] {
		return nil, fmt.Errorf("code #%d was already used", c.N)
	}
	k, err := cardKey(c.Code, n.ID.NetworkGenesis, cs.card, i)
	if err != nil {
		return nil, err
	}
	if k.Pub != cs.pubs[i] {
		return nil, fmt.Errorf("that isn't code #%d", c.N)
	}
	return map[string]any{"card": cs.card, "i": int64(i), "sig": wire.Sign(k, msg(cs.card, i))}, nil
}

// askCodeLocked picks a random unused code number (1-based) to ask for.
func (n *Node) askCodeLocked() int {
	free := n.mem.Card.free()
	if len(free) == 0 {
		return 0
	}
	return free[int(wire.Random(1)[0])%len(free)] + 1
}

func (n *Node) HasCard() bool { n.mu.Lock(); defer n.mu.Unlock(); return n.mem.HasCard() }

// AskCode returns a random unused code number to ask for, 0 if no card.
func (n *Node) AskCode() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.mem.HasCard() {
		return 0
	}
	return n.askCodeLocked()
}

// NewCard makes a code card and returns its 12 codes, which are shown once
// and stored nowhere. The first card is made on the device that created the
// network; a replacement needs 3 unused codes of the current card. Devices
// that are members right now stay members.
func (n *Node) NewCard(old []CardCode) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.mem.HasCard() {
		g, ok := n.st.ByID(n.ID.NetworkGenesis)
		if !ok || g.Author() != n.Me {
			return nil, errors.New("make the first code card on the device that created the network")
		}
	}
	card := wire.B64(wire.Random(9))
	codes := make([]string, CardSize)
	pubs := make([]any, CardSize)
	for i := range codes {
		codes[i] = newCode()
		k, err := cardKey(codes[i], n.ID.NetworkGenesis, card, i)
		if err != nil {
			return nil, err
		}
		pubs[i] = k.Pub
	}
	var keep []any
	for id, d := range n.mem.Devices {
		if !d.Revoked {
			keep = append(keep, id)
		}
	}
	sort.Slice(keep, func(i, j int) bool { return keep[i].(string) < keep[j].(string) })
	body := map[string]any{"card": card, "pubs": pubs, "keep": keep}
	if n.mem.HasCard() {
		sigs := map[string]any{}
		for _, c := range old {
			a, err := n.cardSign(c, func(string, int) []byte { return cardAdminMsg(n.ID.NetworkGenesis, card, pubs, keep) })
			if err != nil {
				return nil, err
			}
			sigs[strconv.Itoa(c.N-1)] = a["sig"]
		}
		if len(sigs) < CardRotateCodes {
			return nil, fmt.Errorf("a new card needs %d different unused codes from the current card", CardRotateCodes)
		}
		body["sigs"] = sigs
	}
	if _, err := n.appendLocked("admincard", body, nil, "any", 0); err != nil {
		return nil, err
	}
	return codes, nil
}

func (n *Node) CreateInvite(kind, role, accountName string, ttlHours float64, opts ...InviteOpts) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	var o InviteOpts
	if len(opts) > 0 {
		o = opts[0]
	}
	if !n.mem.HasCard() && n.mem.isRelay(n.Me) {
		return "", errors.New("relay devices can't invite (until the network has a code card)")
	}
	if !n.mem.IsActive(n.Me) {
		return "", errors.New("this device is not a confirmed member yet (sync first)")
	}
	if kind != "account" {
		kind = "device"
	}
	if kind == "account" && !n.mem.HasCard() && n.mem.Accounts[n.MyAccount()].Role != "admin" {
		return "", errors.New("only admin accounts can invite new accounts")
	}
	if ttlHours <= 0 {
		ttlHours = 72
	}
	token := wire.B64(wire.Random(24))
	body := map[string]any{"kind": kind, "role": role, "tokenHash": wire.B64(wire.SHA256([]byte(token))), "expires": nowMs() + int64(ttlHours*3600_000)}
	if role == "" {
		body["role"] = "member"
	}
	if accountName != "" {
		body["accountName"] = accountName
	}
	if o.ForAccount != "" && kind == "device" {
		ids, err := n.resolveAccounts([]string{o.ForAccount})
		if err != nil {
			return "", err
		}
		body["for"] = ids[0]
	}
	admin, err := n.cardSign(o.Code, func(card string, i int) []byte { return inviteAdminMsg(n.ID.NetworkGenesis, card, i, body) })
	if err != nil {
		return "", err
	}
	if admin != nil {
		body["admin"] = admin
	}
	e, err := n.appendLocked("invite", body, nil, "any", 0)
	if err != nil {
		return "", err
	}
	port := n.BoundPort
	if port == 0 {
		port = n.Config.Port
	}
	seen := map[string]bool{}
	var peers []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			peers = append(peers, s)
		}
	}
	for _, a := range LANAddresses() {
		add(net.JoinHostPort(a.Address, strconv.Itoa(port)))
	}
	add(n.Config.PublicAddr)
	for _, p := range n.Config.Peers {
		add(p)
	}
	return EncodeInvite(Invite{n.ID.NetworkKey, n.ID.NetworkGenesis, e.ID(), token, peers}), nil
}

func (n *Node) RevokeDevice(dev string, code ...CardCode) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	var c CardCode
	if len(code) > 0 {
		c = code[0]
	}
	body := map[string]any{"device": dev}
	admin, err := n.cardSign(c, func(card string, i int) []byte { return revokeAdminMsg(n.ID.NetworkGenesis, card, i, dev) })
	if err != nil {
		return err
	}
	if admin != nil {
		body["admin"] = admin
	}
	_, err = n.appendLocked("revoke", body, nil, "any", 0)
	return err
}

func (n *Node) resolveAccounts(names []string) ([]string, error) {
	var out []string
	for _, name := range names {
		found := ""
		for _, a := range n.mem.Accounts {
			if a.ID == name || strings.EqualFold(a.Name, name) {
				found = a.ID
			}
		}
		if found == "" {
			return nil, fmt.Errorf("unknown account: %s", name)
		}
		out = append(out, found)
	}
	return out, nil
}

type AlertReq struct {
	Title    string   `json:"title"`
	Message  string   `json:"message"`
	Priority string   `json:"priority"`
	To       []string `json:"to"`
	Strict   bool     `json:"strict"`
	TTLHours float64  `json:"ttlHours"`
}

func (n *Node) SendAlert(r AlertReq) (store.Entry, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sendAlertAsLocked(n.Me, n.ID.Sign, r)
}

func (n *Node) sendAlertAsLocked(me string, sign wire.KeyPair, r AlertReq) (store.Entry, error) {
	if n.mem.isRelay(me) {
		return nil, errors.New("relay devices can't send alerts")
	}
	if r.Title == "" {
		return nil, errors.New("title required")
	}
	if r.Priority == "" {
		r.Priority = "normal"
	}
	ok := false
	for _, p := range Priorities {
		ok = ok || p == r.Priority
	}
	if !ok {
		return nil, errors.New("priority must be one of " + strings.Join(Priorities, ", "))
	}
	if !n.mem.IsActive(me) {
		return nil, errors.New("this device is not a confirmed member yet (sync first)")
	}
	if err := n.sendAllowedLocked(me); err != nil {
		return nil, err
	}
	if r.TTLHours <= 0 {
		r.TTLHours = 72
	}
	var audience []string
	var devs []*Device
	if len(r.To) > 0 {
		ids, err := n.resolveAccounts(r.To)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, a := range append(ids, n.mem.AccountOf(me)) {
			if !seen[a] {
				seen[a] = true
				audience = append(audience, a)
				devs = append(devs, n.mem.ActiveDevicesOf(a)...)
			}
		}
	} else {
		for _, d := range n.mem.Devices {
			if r := n.mem.Accounts[d.Account].Role; !d.Revoked && r != "relay" && r != "sender" {
				devs = append(devs, d)
			}
		}
	}
	rec := make([]wire.Recipient, len(devs))
	for i, d := range devs {
		rec[i] = wire.Recipient{ID: d.ID, Box: d.Box}
	}
	sealed := wire.SealFor(rec, map[string]any{"author": me, "title": r.Title, "message": r.Message, "priority": r.Priority, "sentAt": nowMs()})
	carry := "any"
	if audience != nil && r.Strict {
		carry = "audience"
	}
	e, err := n.appendAsLocked(me, sign, "alert", map[string]any{"sealed": sealed}, audience, carry, nowMs()+int64(r.TTLHours*3600_000))
	if err == nil {
		n.noteSentLocked(me)
	}
	return e, err
}

func (n *Node) receiptLevel(alertID, dev string) int { return n.receipts[alertID][dev] }

func (n *Node) SendReceipt(alertID, level string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.sendReceiptLocked(alertID, level)
}

func (n *Node) sendReceiptLocked(alertID, level string) error {
	idx := levelIndex(level)
	if idx < 1 {
		return errors.New("level must be one of " + strings.Join(Levels[1:], ", "))
	}
	a, ok := n.st.ByID(alertID)
	if !ok || a.Withheld() || a.Type() != "alert" {
		return errors.New("unknown alert")
	}
	if n.receiptLevel(alertID, n.Me) >= idx {
		return nil
	}
	_, err := n.appendLocked("receipt", map[string]any{"alert": alertID, "level": level}, a.Audience(), a.Str("carry"), a.Int("expires"))
	return err
}

func (n *Node) readAlert(e store.Entry) map[string]any {
	if c, ok := n.decrypted[e.ID()]; ok {
		return c
	}
	sealed, _ := e.Body()["sealed"].(map[string]any)
	c, err := wire.OpenSealed(n.Me, n.ID.Box, sealed)
	if err != nil {
		return nil
	}
	if a, _ := c["author"].(string); a != e.Author() {
		return nil
	}
	if _, ok := c["title"].(string); !ok {
		return nil
	}
	n.decrypted[e.ID()] = c
	return c
}

// ---------- receiving ----------

func (n *Node) indexReceipt(e store.Entry) {
	lvl := levelIndex(e.BodyStr("level"))
	if lvl < 1 || n.mem.isRelay(e.Author()) {
		return
	}
	id := e.BodyStr("alert")
	m := n.receipts[id]
	if m == nil {
		m = map[string]int{}
		n.receipts[id] = m
	}
	if m[e.Author()] < lvl {
		m[e.Author()] = lvl
	}
}

func (n *Node) activeSet() map[string]bool {
	s := map[string]bool{}
	for id, d := range n.mem.Devices {
		if !d.Revoked {
			s[id] = true
		}
	}
	return s
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

func (n *Node) acceptLocked(e store.Entry, from *Conn) bool {
	if n.stopped {
		return false
	}
	if e == nil || !idRe.MatchString(e.Author()) || e.Seq() < 1 || e.ID() == "" {
		return false
	}
	cur, have := n.st.Get(e.Author(), e.Seq())
	if e.Withheld() {
		if have {
			return false
		}
		if !n.st.Append(store.Stub(e)) {
			return false
		}
		n.forward(e, from)
		return true
	}
	if len(wire.Marshal(e)) > maxEntryBytes {
		return false
	}
	if have && !cur.Withheld() {
		if cur.ID() != e.ID() {
			n.logf("conflict: %s#%d has two versions (ignored the new one)", e.Author(), e.Seq())
		}
		return false
	}
	if have && cur.Pruned() {
		return false // we dropped it on purpose
	}
	var pub string
	if e.Seq() == 1 {
		t := e.Type()
		sign, _ := e.Keys()
		if (t != "genesis" && t != "join") || sign == "" || wire.DeviceIDFor(sign) != e.Author() {
			return false
		}
		pub = sign
	} else {
		first, ok := n.st.Get(e.Author(), 1)
		if !ok || first.Withheld() {
			if len(n.pending[e.Author()]) < 5000 {
				n.pending[e.Author()] = append(n.pending[e.Author()], e)
			}
			return false
		}
		pub, _ = first.Keys()
	}
	if entryID(e) != e.ID() || !wire.Verify(pub, signingBytes(e), e.Str("sig")) {
		return false
	}
	if have && cur.Withheld() && cur.ID() != e.ID() {
		return false
	}
	if n.futureLocked(e) {
		return false
	}
	if e.Seq() > 1 {
		if before, ok := n.st.Get(e.Author(), e.Seq()-1); ok && before.ID() != e.Str("prev") {
			n.logf("fork detected for %s#%d; rejected", e.Author(), e.Seq())
			return false
		}
	}
	if !n.st.Append(e) {
		return false
	}
	if membershipTypes[e.Type()] {
		was := n.activeSet()
		n.mem = ComputeMembership(n.st, n.ID.NetworkGenesis)
		now := n.activeSet()
		changed := len(was) != len(now)
		for d := range now {
			changed = changed || !was[d]
		}
		if changed {
			// What we may share changed: resync, and re-share presence that
			// peers may have dropped while they didn't know the sender yet.
			for _, c := range n.conns {
				n.sendHello(c, false)
				if n.mem.IsActive(c.Peer) {
					for _, p := range n.presence {
						c.Send(map[string]any{"t": "presence", "p": p})
					}
				}
			}
		}
	}
	if e.Type() == "receipt" {
		n.indexReceipt(e)
	}
	n.forward(e, from)
	if e.Seq() == 1 {
		if list, ok := n.pending[e.Author()]; ok {
			delete(n.pending, e.Author())
			sort.Slice(list, func(i, j int) bool { return list[i].Seq() < list[j].Seq() })
			for _, p := range list {
				n.acceptLocked(p, from)
			}
		}
	}
	if e.Type() == "alert" {
		n.handleAlert(e)
	}
	n.notify()
	return true
}

func (n *Node) ringer() string {
	mode := n.opts.Ringer
	if mode == "" {
		mode = n.Config.RingerMode()
	}
	// "app" mode hands alarming to Tenfour.app. If the app isn't connected
	// (quit, crashed, not logged in) for a minute, ring ourselves instead so
	// an alert is never silent.
	if mode == "app" && n.appClients == 0 && time.Since(n.appLastSeen) > time.Minute {
		return "builtin"
	}
	return mode
}

// AppAttach marks the Mac app as connected until the returned func is called.
func (n *Node) AppAttach() func() {
	n.mu.Lock()
	n.appClients++
	n.appLastSeen = time.Now()
	n.mu.Unlock()
	return func() {
		n.mu.Lock()
		n.appClients--
		n.appLastSeen = time.Now()
		n.mu.Unlock()
	}
}

func (n *Node) handleAlert(e store.Entry) {
	if e.Author() == n.Me || n.mem.isRelay(e.Author()) {
		return
	}
	c := n.readAlert(e)
	if c == nil {
		return // not addressed to this device; we only carry it
	}
	if exp := e.Int("expires"); exp != 0 && nowMs() > exp {
		return
	}
	if n.receiptLevel(e.ID(), n.Me) < 1 {
		n.sendReceiptLocked(e.ID(), "received")
	}
	if n.ringer() == "builtin" && n.receiptLevel(e.ID(), n.Me) < 2 && n.started {
		n.ring(e, c, false)
		n.sendReceiptLocked(e.ID(), "shown")
	}
}

func (n *Node) fromName(dev string) string {
	acct := "?"
	if a, ok := n.mem.Accounts[n.mem.AccountOf(dev)]; ok {
		acct = a.Name
	}
	name := dev[:6]
	if d, ok := n.mem.Devices[dev]; ok {
		name = d.Name
	}
	return acct + " (" + name + ")"
}

func (n *Node) ring(e store.Entry, c map[string]any, repeat bool) {
	n.lastRing[e.ID()] = time.Now()
	s := func(k string) string { v, _ := c[k].(string); return v }
	n.logf("ALERT [%s] %s: %s", s("priority"), s("title"), s("message"))
	if !repeat && !n.ringAllowedLocked() {
		n.g.suppressed++ // announced together by floodSummaryLocked
		return
	}
	if n.OnRing != nil {
		n.OnRing(e.ID(), c, repeat)
		return
	}
	go builtinRing(e.ID(), s("priority"), s("title"), s("message"), n.fromName(e.Author()), repeat, n.opts.WebURL, n.Config.OnAlert)
}

// Builtin ringer only: keep nagging until a person on this device reads it.
func (n *Node) escalate() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ringer() != "builtin" {
		return
	}
	now := nowMs()
	var again store.Entry // repeat only the most urgent, newest one per gap
	var againC map[string]any
	var due []string
	for _, e := range n.st.All() {
		if e.Withheld() || e.Type() != "alert" || e.Author() == n.Me {
			continue
		}
		if exp := e.Int("expires"); exp != 0 && now > exp {
			continue
		}
		c := n.readAlert(e)
		if c == nil {
			continue
		}
		lvl := n.receiptLevel(e.ID(), n.Me)
		if lvl < 2 {
			n.ring(e, c, false)
			n.sendReceiptLocked(e.ID(), "shown")
			continue
		}
		if lvl >= 3 || now-e.Int("ts") > 24*3600_000 {
			continue
		}
		gap := map[string]time.Duration{"critical": 20 * time.Second, "high": 2 * time.Minute}[fmt.Sprint(c["priority"])]
		if gap > 0 && time.Since(n.lastRing[e.ID()]) >= gap {
			due = append(due, e.ID())
			rank := func(x store.Entry, xc map[string]any) [2]int64 {
				p := int64(0)
				if xc["priority"] == "critical" {
					p = 1
				}
				return [2]int64{p, x.Int("ts")}
			}
			if again == nil || rank(e, c)[0] > rank(again, againC)[0] || (rank(e, c)[0] == rank(again, againC)[0] && rank(e, c)[1] > rank(again, againC)[1]) {
				again, againC = e, c
			}
		}
	}
	if again != nil {
		for _, id := range due {
			n.lastRing[id] = time.Now()
		}
		n.ring(again, againC, true)
	}
}

func (n *Node) forward(e store.Entry, from *Conn) {
	for _, c := range n.conns {
		if c == from {
			continue
		}
		switch ShareMode(e, c.Peer, n.mem) {
		case "full":
			c.Send(map[string]any{"t": "entries", "list": []any{e}})
		case "stub":
			c.Send(map[string]any{"t": "entries", "list": []any{store.Stub(e)}})
		}
	}
}

// ---------- sync protocol ----------

func (n *Node) sendHello(c *Conn, reply bool) {
	c.Send(map[string]any{"t": "hello", "reply": reply, "have": n.st.HaveMap(), "withheld": n.st.WithheldList(1000)})
}

func asInt(v any) int64 {
	switch x := v.(type) {
	case json.Number:
		i, _ := x.Int64()
		return i
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	}
	return 0
}

func (n *Node) onHello(c *Conn, m map[string]any) {
	have, _ := m["have"].(map[string]any)
	var out []any
	for _, a := range n.st.Authors() {
		last := n.st.LastSeq(a)
		for s := asInt(have[a]) + 1; s <= last; s++ {
			e, ok := n.st.Get(a, s)
			if !ok {
				continue
			}
			switch ShareMode(e, c.Peer, n.mem) {
			case "full":
				out = append(out, e)
			case "stub":
				out = append(out, store.Stub(e))
			}
		}
	}
	if wh, ok := m["withheld"].([]any); ok {
		for _, w := range wh {
			pair, _ := w.([]any)
			if len(pair) != 2 {
				continue
			}
			a, _ := pair[0].(string)
			if e, ok := n.st.Get(a, asInt(pair[1])); ok && !e.Withheld() && ShareMode(e, c.Peer, n.mem) == "full" {
				out = append(out, e)
			}
		}
	}
	for i := 0; i < len(out); i += 200 {
		c.Send(map[string]any{"t": "entries", "list": out[i:min(i+200, len(out))]})
	}
	if r, _ := m["reply"].(bool); !r {
		n.sendHello(c, true)
	}
}

func (n *Node) onMessage(c *Conn, m map[string]any) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch m["t"] {
	case "hello":
		n.onHello(c, m)
	case "entries":
		list, _ := m["list"].([]any)
		entries := make([]store.Entry, 0, len(list))
		for _, x := range list {
			if mm, ok := x.(map[string]any); ok {
				entries = append(entries, store.Entry(mm))
			}
		}
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].Seq() < entries[j].Seq() })
		for _, e := range entries {
			n.acceptLocked(e, c)
		}
	case "presence":
		p, _ := m["p"].(map[string]any)
		n.onPresence(p, c)
	case "ping":
		c.Send(map[string]any{"t": "pong"})
	}
}

// ---------- presence ----------

func linkKind(ip string) string {
	p := net.ParseIP(ip)
	if p == nil {
		return "wan"
	}
	if _, tail, _ := net.ParseCIDR("100.64.0.0/10"); tail.Contains(p) {
		return "tailnet"
	}
	if p.IsPrivate() || p.IsLoopback() || p.IsLinkLocalUnicast() {
		return "lan"
	}
	return "wan"
}

func (n *Node) makePresence() map[string]any {
	links := []any{}
	for _, c := range n.conns {
		links = append(links, map[string]any{"dev": c.Peer, "via": linkKind(c.RemoteIP())})
	}
	port := n.BoundPort
	addrs := []any{}
	for _, a := range LANAddresses() {
		addrs = append(addrs, net.JoinHostPort(a.Address, strconv.Itoa(port)))
	}
	if n.Config.PublicAddr != "" {
		addrs = append(addrs, n.Config.PublicAddr)
	}
	p := map[string]any{"dev": n.Me, "ts": nowMs(), "links": links, "addrs": addrs,
		"os": runtime.GOOS + "/" + runtime.GOARCH, "ver": n.opts.Version}
	p["sig"] = wire.Sign(n.ID.Sign, wire.Canonical(p))
	var norm map[string]any
	_ = wire.Decode(wire.Marshal(p), &norm)
	return norm
}

func (n *Node) onPresence(p map[string]any, from *Conn) {
	dev, _ := p["dev"].(string)
	ts := asInt(p["ts"])
	if dev == "" || ts == 0 || ts <= n.g.heardTs[dev] {
		return
	}
	if cur, ok := n.presence[dev]; ok && asInt(cur["ts"]) >= ts {
		return
	}
	first, ok := n.st.Get(dev, 1)
	if !ok || first.Withheld() {
		return
	}
	rest := map[string]any{}
	for k, v := range p {
		if k != "sig" {
			rest[k] = v
		}
	}
	sig, _ := p["sig"].(string)
	pub, _ := first.Keys()
	if !wire.Verify(pub, wire.Canonical(rest), sig) {
		return
	}
	n.heardLocked(dev, ts)
	n.observeClockLocked(dev, ts)
	if ts > nowMs()+5*60_000 {
		return // alive, but its clock is too far ahead to keep this
	}
	n.presence[dev] = p
	for _, c := range n.conns {
		if c != from && n.mem.IsActive(c.Peer) {
			c.Send(map[string]any{"t": "presence", "p": p})
		}
	}
	n.notify()
}

func (n *Node) tickPresence() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return
	}
	p := n.makePresence()
	n.presence[n.Me] = p
	for _, c := range n.conns {
		if n.mem.IsActive(c.Peer) {
			c.Send(map[string]any{"t": "presence", "p": p})
		}
	}
	_ = writeJSONAtomic(filepath.Join(n.dir, "presence.json"), n.presence, 0o600)
	n.notify()
}

// ---------- change notifications (for the API / app) ----------

func (n *Node) Subscribe() (chan struct{}, func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	ch := make(chan struct{}, 1)
	n.subs[ch] = true
	return ch, func() { n.mu.Lock(); delete(n.subs, ch); n.mu.Unlock() }
}

func (n *Node) notify() {
	for ch := range n.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// ---------- connections ----------

func (n *Node) identity() Identity { return Identity{n.Me, n.ID.Sign} }

func (n *Node) serveConn(c *Conn, addrKey string) {
	n.mu.Lock()
	if c.Peer == n.Me {
		n.mu.Unlock()
		c.Close()
		return
	}
	if ex, ok := n.conns[c.Peer]; ok {
		initOf := func(x *Conn) string {
			if x.Initiator {
				return n.Me
			}
			return x.Peer
		}
		if !(initOf(c) < initOf(ex)) {
			n.mu.Unlock()
			c.Close()
			return
		}
		ex.Close()
	}
	n.conns[c.Peer] = c
	name := c.Peer[:8]
	if d, ok := n.mem.Devices[c.Peer]; ok {
		name = d.Name
	}
	n.logf("linked with %s (%s)", name, c.RemoteIP())
	n.sendHello(c, false)
	if n.mem.IsActive(c.Peer) {
		for _, p := range n.presence {
			c.Send(map[string]any{"t": "presence", "p": p})
		}
	}
	n.notify()
	n.mu.Unlock()
	n.tickPresence() // tell everyone about the new link right away

	c.Run(func(m map[string]any) { n.onMessage(c, m) })

	n.mu.Lock()
	gone := n.conns[c.Peer] == c
	if gone {
		delete(n.conns, c.Peer)
	}
	n.notify()
	n.mu.Unlock()
	if gone {
		n.tickPresence()
	}
}

func (n *Node) Dial(addr string) {
	n.mu.Lock()
	if n.dialing[addr] || n.cancel == nil {
		n.mu.Unlock()
		return
	}
	n.dialing[addr] = true
	n.lastDial[addr] = time.Now()
	n.mu.Unlock()
	go func() {
		defer func() { n.mu.Lock(); delete(n.dialing, addr); n.mu.Unlock() }()
		raw, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			return
		}
		c, err := Handshake(raw, true, n.netKey, n.identity())
		if err != nil {
			raw.Close()
			return
		}
		n.serveConn(c, addr)
	}()
}

func (n *Node) dialKnown() {
	n.mu.Lock()
	type want struct {
		addr string
		gap  time.Duration
	}
	var ws []want
	for _, p := range n.Config.Peers {
		ws = append(ws, want{p, 10 * time.Second})
	}
	for dev, p := range n.presence {
		if dev == n.Me || n.conns[dev] != nil {
			continue
		}
		addrs, _ := p["addrs"].([]any)
		for i, a := range addrs {
			if s, ok := a.(string); ok && i < 8 {
				ws = append(ws, want{s, 60 * time.Second})
			}
		}
	}
	var go_ []string
	for _, w := range ws {
		if n.dialing[w.addr] || time.Since(n.lastDial[w.addr]) < w.gap {
			continue
		}
		if _, _, err := net.SplitHostPort(w.addr); err != nil {
			continue
		}
		go_ = append(go_, w.addr)
	}
	n.mu.Unlock()
	for _, a := range go_ {
		n.Dial(a)
	}
}

// Start listens on host (e.g. "0.0.0.0") and runs until Stop.
func (n *Node) Start(host string) error {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(n.Config.Port)))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	n.mu.Lock()
	n.ln, n.cancel = ln, cancel
	n.BoundPort = ln.Addr().(*net.TCPAddr).Port
	n.started = true
	n.appLastSeen = time.Now() // give the app a minute to connect after boot
	n.mu.Unlock()

	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				c, err := Handshake(raw, false, n.netKey, n.identity())
				if err != nil {
					raw.Close()
					return
				}
				n.serveConn(c, "")
			}()
		}
	}()
	disc := n.opts.Discovery && (n.Config.Discovery == nil || *n.Config.Discovery)
	if disc {
		go runDiscovery(ctx, NetworkTag(n.netKey), n.Me, n.BoundPort, func(d discovered) {
			addr := net.JoinHostPort(d.Host, strconv.Itoa(d.Port))
			n.mu.Lock()
			skip := n.conns[d.Dev] != nil || time.Since(n.lastDial[addr]) < 3*time.Second
			n.mu.Unlock()
			if !skip {
				n.Dial(addr)
			}
		}, n.logf)
	}
	every := func(d time.Duration, f func()) {
		go func() {
			t := time.NewTicker(d)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					f()
				}
			}
		}()
	}
	every(2*time.Second, n.dialKnown)
	every(n.presenceEvery, n.tickPresence)
	every(resyncEvery, func() {
		n.mu.Lock()
		for _, c := range n.conns {
			n.sendHello(c, false)
		}
		n.mu.Unlock()
	})
	every(20*time.Second, func() {
		n.mu.Lock()
		for _, c := range n.conns {
			c.Send(map[string]any{"t": "ping"})
		}
		n.mu.Unlock()
	})
	every(5*time.Second, n.escalate)
	every(guardTickEvery(n.g.minute), n.guardTick)
	every(time.Hour, func() { n.pruneOnce() })
	go func() {
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Second):
			n.pruneOnce()
		}
	}()
	n.dialKnown()
	n.tickPresence()
	n.escalate()
	n.logf("tenfour node %s (%s) listening on %s:%d, ringer=%s", n.ID.DeviceName, n.Me, host, n.BoundPort, n.ringer())
	return nil
}

func (n *Node) Stop() {
	n.mu.Lock()
	n.started = false
	n.stopped = true // after this, nothing writes to disk
	if n.cancel != nil {
		n.cancel()
	}
	if n.ln != nil {
		n.ln.Close()
	}
	conns := make([]*Conn, 0, len(n.conns))
	for _, c := range n.conns {
		conns = append(conns, c)
	}
	n.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

// ---------- test/inspection helpers ----------

func (n *Node) Linked(dev string) bool { n.mu.Lock(); defer n.mu.Unlock(); return n.conns[dev] != nil }
func (n *Node) IsMember(dev string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.mem.IsActive(dev)
}
func (n *Node) Has(author string, seq int64) (full bool, stub bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	e, ok := n.st.Get(author, seq)
	return ok && !e.Withheld(), ok && e.Withheld()
}
func (n *Node) ReceiptLevel(alertID, dev string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.receiptLevel(alertID, dev)
}
func (n *Node) ReadAlertByID(id string) map[string]any {
	n.mu.Lock()
	defer n.mu.Unlock()
	e, ok := n.st.ByID(id)
	if !ok || e.Withheld() {
		return nil
	}
	return n.readAlert(e)
}
func (n *Node) EntryCount() int { n.mu.Lock(); defer n.mu.Unlock(); return len(n.st.All()) }
