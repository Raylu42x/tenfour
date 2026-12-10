package mesh

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"tenfour/internal/wire"
)

func waitFor(t *testing.T, label string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", label)
}

func setPort0(t *testing.T, dir string) {
	var c map[string]any
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		json.Unmarshal(b, &c)
	}
	if c == nil {
		c = map[string]any{}
	}
	c["port"], c["peers"] = 0, []string{}
	b, _ := json.Marshal(c)
	os.WriteFile(filepath.Join(dir, "config.json"), b, 0o644)
}

func openNode(t *testing.T, dir string) *Node {
	t.Helper()
	n, err := Open(dir, Options{Log: func(string) {}, Ringer: "builtin"})
	if err != nil {
		t.Fatal(err)
	}
	n.OnRing = func(string, map[string]any, bool) {}
	n.OnNotice = func(Notice, bool, bool) {}
	if err := n.Start("127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return n
}

func addr(n *Node) string { return fmt.Sprintf("127.0.0.1:%d", n.BoundPort) }

type mesh4 struct{ A, B, R, C *Node }

// Topology  B — A — R — C : C can only reach A through the relay R.
func setup(t *testing.T) (mesh4, string) {
	root := t.TempDir()
	d := func(s string) string { return filepath.Join(root, s) }
	if err := Init(d("A"), "alice", "mac"); err != nil {
		t.Fatal(err)
	}
	setPort0(t, d("A"))
	A := openNode(t, d("A"))
	join := func(name, code, device, account string) {
		if err := Join(d(name), code, device, account); err != nil {
			t.Fatal(err)
		}
		setPort0(t, d(name))
	}
	c1, _ := A.CreateInvite("device", "", "", 72)
	join("B", c1, "pi", "")
	c2, _ := A.CreateInvite("account", "", "relay", 72)
	join("R", c2, "vps", "relay")
	c3, _ := A.CreateInvite("account", "", "mom", 72)
	join("C", c3, "laptop", "mom")
	B, R, C := openNode(t, d("B")), openNode(t, d("R")), openNode(t, d("C"))
	B.Dial(addr(A))
	R.Dial(addr(A))
	C.Dial(addr(R))
	all := []*Node{A, B, R, C}
	waitFor(t, "membership everywhere", func() bool {
		for _, x := range all {
			for _, y := range all {
				if !x.IsMember(y.Me) {
					return false
				}
			}
		}
		return true
	})
	return mesh4{A, B, R, C}, c3
}

func TestMesh(t *testing.T) {
	m, momCode := setup(t)
	A, B, R, C := m.A, m.B, m.R, m.C

	t.Run("join markers", func(t *testing.T) {
		var kinds []string
		for _, e := range B.View().Events {
			kinds = append(kinds, e.Kind+":"+e.Account)
		}
		sort.Strings(kinds)
		want := "[account-joined:mom account-joined:relay created:alice device-added:alice]"
		if fmt.Sprint(kinds) != want {
			t.Fatalf("got %v", kinds)
		}
	})

	t.Run("who is on the network: routes", func(t *testing.T) {
		find := func(v View, name string) *NodeView {
			for _, x := range v.Graph.Nodes {
				if x.Name == name {
					return x
				}
			}
			return nil
		}
		waitFor(t, "C sees mac via vps", func() bool {
			m := find(C.View(), "mac")
			return m != nil && m.Online && m.Direct == "" && fmt.Sprint(m.Route) == "[vps]"
		})
		waitFor(t, "C sees pi via vps, mac", func() bool { return fmt.Sprint(find(C.View(), "pi").Route) == "[vps mac]" })
		if v := find(C.View(), "vps"); v.Direct != "lan" || v.Platform == "" {
			t.Fatalf("vps: %+v", v)
		}
	})

	t.Run("alert crosses relay, 10-4 comes back", func(t *testing.T) {
		e, err := A.SendAlert(AlertReq{Title: "Smoke alarm", Message: "kitchen", Priority: "high"})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, "C reads", func() bool { c := C.ReadAlertByID(e.ID()); return c != nil && c["message"] == "kitchen" })
		waitFor(t, "shown reaches A", func() bool { return A.ReceiptLevel(e.ID(), C.Me) >= 2 })
		C.SendReceipt(e.ID(), "read")
		C.SendReceipt(e.ID(), "10-4")
		waitFor(t, "10-4 reaches B", func() bool { return B.ReceiptLevel(e.ID(), C.Me) == 4 })
	})

	t.Run("audience alert: relay carries but can't read", func(t *testing.T) {
		e, _ := A.SendAlert(AlertReq{Title: "For mom", To: []string{"mom"}})
		waitFor(t, "delivery", func() bool { f, _ := R.Has(A.Me, e.Seq()); return f && C.ReadAlertByID(e.ID()) != nil })
		if R.ReadAlertByID(e.ID()) != nil {
			t.Fatal("relay decrypted")
		}
		waitFor(t, "own device reads", func() bool { return B.ReadAlertByID(e.ID()) != nil })
	})

	t.Run("strict alert only over allowed devices", func(t *testing.T) {
		e, _ := A.SendAlert(AlertReq{Title: "Strict", To: []string{"mom"}, Strict: true})
		waitFor(t, "R gets stub", func() bool { _, s := R.Has(A.Me, e.Seq()); return s })
		time.Sleep(300 * time.Millisecond)
		if f, _ := C.Has(A.Me, e.Seq()); f {
			t.Fatal("C got strict content via relay")
		}
		C.Dial(addr(A))
		waitFor(t, "C gets it directly", func() bool { f, _ := C.Has(A.Me, e.Seq()); return f })
		if f, _ := R.Has(A.Me, e.Seq()); f {
			t.Fatal("relay holds strict content")
		}
	})

	t.Run("invite works once", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "X")
		if err := Join(dir, momCode, "thief", "mom2"); err != nil {
			t.Fatal(err)
		}
		setPort0(t, dir)
		X := openNode(t, dir)
		X.Dial(addr(A))
		waitFor(t, "A sees attempt", func() bool { f, _ := A.Has(X.Me, 1); return f })
		if A.IsMember(X.Me) {
			t.Fatal("reused invite accepted")
		}
	})

	t.Run("other network can't link", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "O")
		Init(dir, "stranger", "evil")
		setPort0(t, dir)
		O := openNode(t, dir)
		O.Dial(addr(A))
		time.Sleep(400 * time.Millisecond)
		if A.Linked(O.Me) {
			t.Fatal("foreign device linked")
		}
	})

	t.Run("relay accounts are never recipients", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "V")
		code, _ := A.CreateInvite("account", "relay", "vpsrelay", 72)
		Join(dir, code, "vps2", "vpsrelay")
		setPort0(t, dir)
		V := openNode(t, dir)
		V.Dial(addr(A))
		waitFor(t, "A knows relay", func() bool { return A.IsMember(V.Me) })
		e, _ := A.SendAlert(AlertReq{Title: "everyone"})
		keys := e.Body()["sealed"].(map[string]any)["keys"].(map[string]any)
		if _, ok := keys[V.Me]; ok {
			t.Fatal("relay got a key")
		}
		waitFor(t, "relay carries it", func() bool { f, _ := V.Has(A.Me, e.Seq()); return f })
	})

	t.Run("revoke", func(t *testing.T) {
		A.RevokeDevice(B.Me)
		waitFor(t, "revocation spreads", func() bool { return !C.IsMember(B.Me) })
		e, _ := A.SendAlert(AlertReq{Title: "after revoke"})
		keys := e.Body()["sealed"].(map[string]any)["keys"].(map[string]any)
		if _, ok := keys[B.Me]; ok {
			t.Fatal("revoked device still a recipient")
		}
	})
}

func TestTornLog(t *testing.T) {
	dir := t.TempDir()
	Init(dir, "a", "b")
	n, _ := Open(dir, Options{Log: func(string) {}})
	before := n.EntryCount()
	files, _ := os.ReadDir(filepath.Join(dir, "log"))
	f, _ := os.OpenFile(filepath.Join(dir, "log", files[0].Name()), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"half a li`)
	f.Close()
	n2, _ := Open(dir, Options{Log: func(string) {}})
	if n2.EntryCount() != before {
		t.Fatal("torn line changed count")
	}
	n2.SendAlert(AlertReq{Title: "after crash"})
	n3, _ := Open(dir, Options{Log: func(string) {}})
	if n3.EntryCount() != before+1 {
		t.Fatalf("want %d got %d", before+1, n3.EntryCount())
	}
}

func init() { AdminIterations = 1000 } // keep tests fast

func TestCodeCard(t *testing.T) {
	m, _ := setup(t)
	A, B, R, C := m.A, m.B, m.R, m.C

	if _, err := B.NewCard(nil); err == nil {
		t.Fatal("only the genesis device may make the first card")
	}
	codes, err := A.NewCard(nil)
	if err != nil || len(codes) != CardSize {
		t.Fatal(err)
	}
	code := func(n int) CardCode { return CardCode{N: n, Code: codes[n-1]} }
	waitFor(t, "card spreads", func() bool { return C.HasCard() && B.HasCard() && R.HasCard() })
	for _, x := range []*Node{A, B, R, C} {
		if !x.IsMember(B.Me) || !x.IsMember(C.Me) {
			t.Fatal("existing members must be kept")
		}
	}

	if _, err := A.CreateInvite("device", "", "", 72); err == nil {
		t.Fatal("invite without a code")
	}
	if _, err := A.CreateInvite("device", "", "", 72, InviteOpts{Code: CardCode{N: 1, Code: codes[1]}}); err == nil {
		t.Fatal("code #2 accepted as #1")
	}

	t.Run("stolen device can't add a device", func(t *testing.T) {
		B.mu.Lock()
		token := "stolen-token-0123456789"
		inv, _ := B.appendLocked("invite", map[string]any{"kind": "device", "role": "member",
			"tokenHash": wire.B64(wire.SHA256([]byte(token))), "expires": nowMs() + 3600_000}, nil, "any", 0)
		B.mu.Unlock()
		dir := filepath.Join(t.TempDir(), "X")
		Join(dir, EncodeInvite(Invite{B.ID.NetworkKey, B.ID.NetworkGenesis, inv.ID(), token, nil}), "evil", "")
		setPort0(t, dir)
		X := openNode(t, dir)
		X.Dial(addr(B))
		time.Sleep(700 * time.Millisecond)
		if A.IsMember(X.Me) || B.IsMember(X.Me) {
			t.Fatal("unsigned invite admitted a device")
		}
	})

	t.Run("a code works once, from any device, for any account", func(t *testing.T) {
		// typed on C (mom's laptop), inviting a new device for alice
		inv, err := C.CreateInvite("device", "", "", 72, InviteOpts{Code: code(5), ForAccount: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(t.TempDir(), "Y")
		Join(dir, inv, "ipad", "")
		setPort0(t, dir)
		Y := openNode(t, dir)
		Y.Dial(addr(R))
		waitFor(t, "A accepts Y into alice", func() bool {
			return A.IsMember(Y.Me) && A.mem.AccountOf(Y.Me) == A.MyAccount()
		})
		waitFor(t, "B sees #5 spent", func() bool { return B.AskCode() != 0 && !contains(B.View().Me.CardFree, 5) })
		if _, err := B.CreateInvite("device", "", "", 72, InviteOpts{Code: code(5)}); err == nil {
			t.Fatal("code #5 used twice")
		}
	})

	t.Run("removal needs a code", func(t *testing.T) {
		B.RevokeDevice(C.Me)
		time.Sleep(300 * time.Millisecond)
		if !A.IsMember(C.Me) {
			t.Fatal("unsigned revoke applied")
		}
		if err := A.RevokeDevice(B.Me, code(7)); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "signed revoke spreads", func() bool { return !C.IsMember(B.Me) })
	})

	t.Run("new card needs 3 old codes", func(t *testing.T) {
		if _, err := A.NewCard([]CardCode{code(1), code(2)}); err == nil {
			t.Fatal("new card with 2 codes")
		}
		codes2, err := A.NewCard([]CardCode{code(1), code(2), code(3)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := A.CreateInvite("device", "", "", 72, InviteOpts{Code: code(9)}); err == nil {
			t.Fatal("old card still works")
		}
		if _, err := A.CreateInvite("device", "", "", 72, InviteOpts{Code: CardCode{N: 9, Code: codes2[8]}}); err != nil {
			t.Fatal(err)
		}
		if !A.IsMember(C.Me) || !A.IsMember(R.Me) {
			t.Fatal("members dropped by new card")
		}
	})
}

func contains(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestRelayCantSpeak(t *testing.T) {
	m, _ := setup(t)
	A := m.A
	dir := filepath.Join(t.TempDir(), "V")
	code, _ := A.CreateInvite("account", "relay", "vpsrelay", 72)
	Join(dir, code, "vps2", "vpsrelay")
	setPort0(t, dir)
	V := openNode(t, dir)
	V.Dial(addr(A))
	waitFor(t, "A knows relay", func() bool { return A.IsMember(V.Me) })
	if _, err := V.SendAlert(AlertReq{Title: "x"}); err == nil {
		t.Fatal("relay sent an alert")
	}
	if _, err := V.CreateInvite("device", "", "", 72); err == nil {
		t.Fatal("relay invited")
	}
	// A hacked relay that skips its own check: carried, but nobody shows it.
	V.mu.Lock()
	acct := V.mem.Accounts[V.mem.AccountOf(V.Me)]
	acct.Role = "member"
	V.mu.Unlock()
	fake, err := V.SendAlert(AlertReq{Title: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "A carries the fake", func() bool { f, _ := A.Has(V.Me, fake.Seq()); return f })
	for _, a := range A.View().Alerts {
		if a.From.Device == V.Me {
			t.Fatal("relay alert shown")
		}
	}
}

func TestEmergencySender(t *testing.T) {
	m, _ := setup(t)
	A, R, C := m.A, m.R, m.C
	code, _ := A.CreateInvite("account", "sender", "emergency", 72)
	path, err := R.SetupEmergency(code, "open sesame 123", 2, 1)
	if err != nil || path == "" {
		t.Fatal(err)
	}
	dev := R.emg.cfg.Device
	waitFor(t, "sender is a member everywhere", func() bool { return A.IsMember(dev) && C.IsMember(dev) })

	if _, err := R.EmergencySend("", AlertReq{Title: "x"}); err == nil {
		t.Fatal("sent while locked")
	}
	if _, err := R.UnlockEmergency("wrong key!!"); err == nil {
		t.Fatal("wrong key unlocked")
	}
	tok, err := R.UnlockEmergency("open sesame 123")
	if err != nil {
		t.Fatal(err)
	}
	id, err := R.EmergencySend(tok, AlertReq{Title: "Help", Message: "at home", Priority: "critical"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "C reads it and receipts come back", func() bool {
		st := R.EmergencyStatusFor(tok)
		return len(st.Sent) == 1 && st.Sent[0].Devices["laptop"] >= 1
	})
	for _, a := range C.View().Alerts {
		if a.ID == id && a.Title != "Help" {
			t.Fatal("C can't read the emergency alert")
		}
	}
	if _, err := R.EmergencySend(tok, AlertReq{Title: "2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := R.EmergencySend(tok, AlertReq{Title: "3"}); err == nil {
		t.Fatal("went over the message limit")
	}
	R.EndEmergency(tok)
	if _, err := R.EmergencySend(tok, AlertReq{Title: "after"}); err == nil {
		t.Fatal("sent after terminate")
	}
	if R.EmergencyStatusFor(tok).Unlocked {
		t.Fatal("still unlocked")
	}
	// lockout after 5 wrong keys
	for i := 0; i < 5; i++ {
		R.UnlockEmergency("nope nope nope")
	}
	if _, err := R.UnlockEmergency("open sesame 123"); err == nil {
		t.Fatal("not locked out")
	}
	// the sender never receives alerts
	e, _ := A.SendAlert(AlertReq{Title: "to everyone"})
	if _, ok := e.Body()["sealed"].(map[string]any)["keys"].(map[string]any)[dev]; ok {
		t.Fatal("sender got a key")
	}
}
