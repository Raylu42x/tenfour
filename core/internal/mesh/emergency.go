package mesh

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"tenfour/internal/wire"
)

// Emergency sender: the Beacon replacement.
//
// A node (normally the VPS) can host one extra identity, the "emergency"
// device, in an account with the role "sender": it may send alerts but is
// never a recipient. Its signing key is stored encrypted with an unlock key
// that only you know (emergency.json). A secret web link lets you type that
// key from any browser, which unlocks a session for a few minutes during
// which a limited number of alerts can be sent. Ending the session (or the
// timer) wipes the key from memory again.
//
// So a stolen or hacked VPS can't send anything without the unlock key, and
// the unlock page can't be guessed at quickly: 5 wrong keys lock it for 15
// minutes, doubling each time.

const emergencyFile = "emergency.json"

type EmergencyConfig struct {
	Device  string `json:"device"`
	SignPub string `json:"signPub"`
	Salt    string `json:"salt"`
	Locked  string `json:"locked"` // AES-GCM(signing seed) under PBKDF2(unlock key)
	Path    string `json:"path"`   // secret part of the link
	Max     int    `json:"max"`    // alerts per session
	Minutes int    `json:"minutes"`
}

type emergencySession struct {
	token   string
	sign    wire.KeyPair
	expires time.Time
	left    int
	sent    []string
	timer   *time.Timer
}

type emergencyState struct {
	cfg      *EmergencyConfig
	session  *emergencySession
	fails    int
	lockouts int
	until    time.Time
}

const MinUnlockKey = 10

func unlockKey(key string, salt []byte) []byte {
	k, _ := pbkdf2.Key(sha256.New, key, salt, AdminIterations, 32)
	return k
}

func (n *Node) loadEmergency() {
	var c EmergencyConfig
	if readJSON(filepath.Join(n.dir, emergencyFile), &c) == nil && c.Device != "" {
		n.emg.cfg = &c
	}
}

// EmergencyPath is the secret link path, or "" if this node hosts no sender.
func (n *Node) EmergencyPath() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.emg.cfg == nil {
		return ""
	}
	return n.emg.cfg.Path
}

// SetupEmergency redeems an invite (an account invite with role "sender") as
// the emergency device hosted by this node. Its key is locked with `key`.
func (n *Node) SetupEmergency(code, key string, max, minutes int) (string, error) {
	if len(key) < MinUnlockKey {
		return "", fmt.Errorf("the unlock key must be at least %d characters", MinUnlockKey)
	}
	inv, err := DecodeInvite(code)
	if err != nil {
		return "", err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if inv.G != n.ID.NetworkGenesis {
		return "", errors.New("that invite is for a different network")
	}
	if n.emg.cfg != nil {
		return "", errors.New("this device already hosts an emergency sender (delete emergency.json to start over)")
	}
	if max <= 0 {
		max = 5
	}
	if minutes <= 0 {
		minutes = 5
	}
	sign, box := wire.NewSignKeys(), wire.NewBoxKeys()
	e := newFirstEntry("join", sign, box, map[string]any{"invite": inv.I, "token": inv.T, "deviceName": "emergency", "accountName": "emergency"})
	var norm = e
	_ = wire.Decode(wire.Marshal(e), &norm)
	salt := wire.Random(16)
	cfg := &EmergencyConfig{Device: e.Author(), SignPub: sign.Pub, Salt: wire.B64(salt),
		Locked: wire.B64(wire.AEADSeal(unlockKey(key, salt), []byte(sign.Priv))),
		Path:   wire.B64(wire.Random(18)), Max: max, Minutes: minutes}
	if err := writeJSONAtomic(filepath.Join(n.dir, emergencyFile), cfg, 0o600); err != nil {
		return "", err
	}
	if !n.acceptLocked(norm, nil) {
		os.Remove(filepath.Join(n.dir, emergencyFile))
		return "", errors.New("could not store the join")
	}
	n.emg.cfg = cfg
	return cfg.Path, nil
}

type EmergencyStatus struct {
	Unlocked bool            `json:"unlocked"`
	Left     int             `json:"left"`
	Seconds  int             `json:"seconds"`
	Max      int             `json:"max"`
	Member   bool            `json:"member"`
	Accounts []string        `json:"accounts"`
	Sent     []EmergencySent `json:"sent"`
	LockedS  int             `json:"lockedSeconds,omitempty"` // too many wrong keys
}

type EmergencySent struct {
	ID       string         `json:"id"`
	Title    string         `json:"title"`
	Priority string         `json:"priority"`
	Ts       int64          `json:"ts"`
	Devices  map[string]int `json:"devices"` // device name -> level index (0 none … 4 10-4)
}

func (n *Node) emgSessionLocked(token string) *emergencySession {
	s := n.emg.session
	if s == nil || token == "" || subtle.ConstantTimeCompare([]byte(s.token), []byte(token)) != 1 {
		return nil
	}
	if time.Now().After(s.expires) {
		n.endEmergencyLocked()
		return nil
	}
	return s
}

func (n *Node) endEmergencyLocked() {
	if s := n.emg.session; s != nil {
		if s.timer != nil {
			s.timer.Stop()
		}
		s.sign = wire.KeyPair{}
		n.emg.session = nil
		n.logf("emergency session ended")
	}
}

// UnlockEmergency checks the unlock key and starts a session (replacing any
// other). Returns the session token.
func (n *Node) UnlockEmergency(key string) (string, error) {
	n.mu.Lock()
	cfg := n.emg.cfg
	if cfg == nil {
		n.mu.Unlock()
		return "", errors.New("no emergency sender here")
	}
	if wait := time.Until(n.emg.until); wait > 0 {
		n.mu.Unlock()
		return "", fmt.Errorf("too many wrong keys; try again in %d minutes", int(wait.Minutes())+1)
	}
	n.mu.Unlock()

	seed, err := wire.AEADOpen(unlockKey(key, wire.UnB64(cfg.Salt)), wire.UnB64(cfg.Locked)) // slow on purpose, outside the lock

	n.mu.Lock()
	defer n.mu.Unlock()
	if err != nil {
		n.emg.fails++
		n.logf("emergency: wrong unlock key (%d)", n.emg.fails)
		if n.emg.fails >= 5 {
			n.emg.fails = 0
			n.emg.until = time.Now().Add(15 * time.Minute << n.emg.lockouts)
			n.emg.lockouts = min(n.emg.lockouts+1, 6)
		}
		return "", errors.New("wrong key")
	}
	n.emg.fails, n.emg.lockouts = 0, 0
	n.endEmergencyLocked()
	s := &emergencySession{token: wire.B64(wire.Random(24)), sign: wire.KeyPair{Pub: cfg.SignPub, Priv: string(seed)},
		expires: time.Now().Add(time.Duration(cfg.Minutes) * time.Minute), left: cfg.Max}
	s.timer = time.AfterFunc(time.Until(s.expires)+time.Second, func() {
		n.mu.Lock()
		if n.emg.session == s {
			n.endEmergencyLocked()
		}
		n.mu.Unlock()
	})
	n.emg.session = s
	n.logf("emergency session unlocked for %d minutes", cfg.Minutes)
	return s.token, nil
}

func (n *Node) EndEmergency(token string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.emgSessionLocked(token) != nil {
		n.endEmergencyLocked()
	}
}

func (n *Node) EmergencySend(token string, r AlertReq) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	s := n.emgSessionLocked(token)
	if s == nil {
		return "", errors.New("session ended; unlock again")
	}
	if s.left <= 0 {
		return "", errors.New("no messages left in this session")
	}
	e, err := n.sendAlertAsLocked(n.emg.cfg.Device, s.sign, r)
	if err != nil {
		return "", err
	}
	s.left--
	s.sent = append(s.sent, e.ID())
	n.emgTitles[e.ID()] = [2]string{r.Title, r.Priority}
	return e.ID(), nil
}

func (n *Node) EmergencyStatusFor(token string) EmergencyStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	st := EmergencyStatus{Accounts: []string{}, Sent: []EmergencySent{}}
	if wait := time.Until(n.emg.until); wait > 0 {
		st.LockedS = int(wait.Seconds())
	}
	cfg := n.emg.cfg
	if cfg == nil {
		return st
	}
	st.Max = cfg.Max
	st.Member = n.mem.IsActive(cfg.Device)
	s := n.emgSessionLocked(token)
	if s == nil {
		return st
	}
	st.Unlocked, st.Left, st.Seconds = true, s.left, int(time.Until(s.expires).Seconds())
	for _, a := range n.mem.AccountList() {
		if a.Role != "relay" && a.Role != "sender" {
			st.Accounts = append(st.Accounts, a.Name)
		}
	}
	sort.Strings(st.Accounts)
	for _, id := range s.sent {
		e, ok := n.st.ByID(id)
		if !ok {
			continue
		}
		es := EmergencySent{ID: id, Ts: e.Int("ts"), Devices: map[string]int{}}
		// The sender can't decrypt its own alert; remember what it sent instead.
		if m, ok := n.emgTitles[id]; ok {
			es.Title, es.Priority = m[0], m[1]
		}
		keys, _ := e.Body()["sealed"].(map[string]any)["keys"].(map[string]any)
		for dev := range keys {
			name := dev[:6]
			if d, ok := n.mem.Devices[dev]; ok {
				name = d.Name
			}
			es.Devices[name] = n.receipts[id][dev]
		}
		st.Sent = append(st.Sent, es)
	}
	return st
}
