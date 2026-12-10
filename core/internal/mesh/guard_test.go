package mesh

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tenfour/internal/store"
	"tenfour/internal/wire"
)

// noticeLog collects notices raised on a node (set before Start).
type noticeLog struct {
	mu   sync.Mutex
	list []Notice
}

func (l *noticeLog) hook(nt Notice, local, web bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, nt)
}

func (l *noticeLog) find(kind string) *Notice {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.list {
		if l.list[i].Kind == kind {
			x := l.list[i]
			return &x
		}
	}
	return nil
}

func soloNode(t *testing.T) *Node {
	dir := filepath.Join(t.TempDir(), "A")
	if err := Init(dir, "alice", "mac"); err != nil {
		t.Fatal(err)
	}
	setPort0(t, dir)
	return openNode(t, dir)
}

func TestPrune(t *testing.T) {
	A := soloNode(t)
	low, _ := A.SendAlert(AlertReq{Title: "backup done", Priority: "low", TTLHours: 1})
	crit, _ := A.SendAlert(AlertReq{Title: "fire", Priority: "critical", TTLHours: 1})
	A.SendReceipt(low.ID(), "read")
	A.SendReceipt(crit.ID(), "read")
	day := int64(24 * 3600_000)
	at := func(now int64) int { A.mu.Lock(); defer A.mu.Unlock(); return A.pruneLocked(now) }

	if got := at(nowMs() + 3*day); got != 0 {
		t.Fatalf("pruned %d inside the grace period", got)
	}
	if got := at(nowMs() + 9*day); got != 2 { // low alert + its receipt
		t.Fatalf("after 9 days pruned %d, want 2", got)
	}
	if _, stub := A.Has(A.Me, low.Seq()); !stub {
		t.Fatal("low alert should be a stub")
	}
	if full, _ := A.Has(A.Me, crit.Seq()); !full {
		t.Fatal("critical alert kept for 90 days")
	}
	if got := at(nowMs() + 92*day); got != 2 {
		t.Fatalf("after 92 days pruned %d, want 2", got)
	}
	for _, a := range A.View().Alerts {
		t.Fatalf("pruned alert still listed: %s", a.Title)
	}
	A.mu.Lock()
	if wl := A.st.WithheldList(10); len(wl) != 0 {
		t.Fatalf("pruned stubs must not be requested from peers: %v", wl)
	}
	// A full copy offered later (by a peer that kept it) is refused.
	full := store.Entry{}
	for k, v := range low {
		full[k] = v
	}
	if A.acceptLocked(full, nil) {
		t.Fatal("re-accepted a pruned entry")
	}
	A.mu.Unlock()

	// The rewrite is on disk: reopening keeps the stubs and the chain.
	st, err := store.Open(A.dir)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := st.Get(A.Me, low.Seq())
	if !e.Pruned() || e.ID() != low.ID() {
		t.Fatalf("on disk: %v", e)
	}
	if last, _ := st.Last(A.Me); last.Seq() != A.st.LastSeq(A.Me) {
		t.Fatal("log lost entries")
	}
	if _, err := A.SendAlert(AlertReq{Title: "after prune"}); err != nil {
		t.Fatal(err)
	}
}

func TestClockGuard(t *testing.T) {
	m, _ := setup(t)
	A, B := m.A, m.B

	// A membership change dated an hour ahead is refused...
	A.mu.Lock()
	_, err := A.appendAtLocked(nowMs()+3600_000, A.Me, A.ID.Sign, "revoke", map[string]any{"device": "nobody12345"}, nil, "any", 0)
	A.mu.Unlock()
	if err == nil {
		t.Fatal("accepted a revoke dated an hour ahead")
	}
	// ...an alert dated ahead is not (it only looks odd).
	A.mu.Lock()
	_, err = A.appendAtLocked(nowMs()+3600_000, A.Me, A.ID.Sign, "receipt", map[string]any{"alert": "x", "level": "received"}, nil, "any", 0)
	A.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// Presence from a device whose clock is 7 minutes fast: still counts as
	// alive, gets flagged, isn't stored.
	var got noticeLog
	B.mu.Lock()
	B.OnNotice = got.hook
	p := map[string]any{"dev": A.Me, "ts": nowMs() + 7*60_000, "links": []any{}, "addrs": []any{}}
	p["sig"] = wire.Sign(A.ID.Sign, wire.Canonical(p))
	var norm map[string]any
	_ = wire.Decode(wire.Marshal(p), &norm)
	B.onPresence(norm, nil)
	B.mu.Unlock()
	nt := got.find("clock")
	if nt == nil || !strings.Contains(nt.Message, "ahead") {
		t.Fatalf("no clock notice: %+v", got.list)
	}
	for _, x := range B.View().Graph.Nodes {
		if x.ID == A.Me && (x.ClockOffset == nil || *x.ClockOffset < 6*60_000) {
			t.Fatalf("offset not shown: %+v", x)
		}
	}
}

func TestSendRateLimit(t *testing.T) {
	A := soloNode(t)
	for i := 0; i < sendPerMinute; i++ {
		if _, err := A.SendAlert(AlertReq{Title: "spam"}); err != nil {
			t.Fatalf("alert %d: %v", i, err)
		}
	}
	if _, err := A.SendAlert(AlertReq{Title: "one too many"}); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("want rate limit, got %v", err)
	}
}

func TestRingFloodAndEscalation(t *testing.T) {
	old := guardMinute
	guardMinute = 40 * time.Millisecond
	t.Cleanup(func() { guardMinute = old })
	m, _ := setup(t)
	A, B := m.A, m.B

	var rings, aNotes, bNotes noticeLog
	B.mu.Lock()
	B.OnRing = func(id string, c map[string]any, repeat bool) {
		if !repeat {
			rings.hook(Notice{Kind: "ring"}, true, false)
		}
	}
	B.OnNotice = bNotes.hook
	B.mu.Unlock()
	A.mu.Lock()
	A.OnNotice = aNotes.hook
	A.mu.Unlock()

	// 10 alerts at once: B rings for a few, then one summary.
	for i := 0; i < 10; i++ {
		A.SendAlert(AlertReq{Title: "disk", Priority: "normal"})
	}
	waitFor(t, "flood summary on B", func() bool { return bNotes.find("flood") != nil })
	rings.mu.Lock()
	n := len(rings.list)
	rings.mu.Unlock()
	if n > ringsPerMinute {
		t.Fatalf("rang %d times", n)
	}

	// Nobody reads a critical alert: after "5 minutes" the sender is told.
	A.mu.Lock()
	A.Config.EscalateMinutes = 1
	A.mu.Unlock()
	e, err := A.SendAlert(AlertReq{Title: "water leak", Priority: "critical"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "unread notice on A", func() bool { nt := aNotes.find("unread"); return nt != nil && nt.Alert == e.ID() })
	if nt := aNotes.find("unread"); !strings.Contains(nt.Title, "water leak") {
		t.Fatalf("title: %+v", nt)
	}
}

func TestEscalationSkippedWhenRead(t *testing.T) {
	old := guardMinute
	guardMinute = 200 * time.Millisecond
	t.Cleanup(func() { guardMinute = old })
	m, _ := setup(t)
	A, B := m.A, m.B
	var aNotes noticeLog
	A.mu.Lock()
	A.OnNotice = aNotes.hook
	A.Config.EscalateMinutes = 1
	A.mu.Unlock()
	e, _ := A.SendAlert(AlertReq{Title: "door open", Priority: "critical"})
	waitFor(t, "B has it", func() bool { return B.ReadAlertByID(e.ID()) != nil })
	B.SendReceipt(e.ID(), "read")
	waitFor(t, "A sees read", func() bool { return A.ReceiptLevel(e.ID(), B.Me) >= 3 })
	time.Sleep(600 * time.Millisecond)
	if nt := aNotes.find("unread"); nt != nil {
		t.Fatalf("escalated a read alert: %+v", nt)
	}
}

func TestWatchdog(t *testing.T) {
	old, oldP := guardMinute, presenceEvery
	guardMinute, presenceEvery = 100*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { guardMinute, presenceEvery = old, oldP })
	m, _ := setup(t)
	A, C := m.A, m.C
	var notes noticeLog
	A.mu.Lock()
	A.OnNotice = notes.hook
	A.Config.Watch = []string{"laptop"}
	A.Config.WatchdogMinutes = 3
	A.mu.Unlock()
	waitFor(t, "A hears C", func() bool { A.mu.Lock(); defer A.mu.Unlock(); _, ok := A.g.heard[C.Me]; return ok })
	time.Sleep(400 * time.Millisecond)
	if nt := notes.find("down"); nt != nil {
		t.Fatalf("C is up: %+v", nt)
	}
	C.Stop()
	waitFor(t, "C reported offline", func() bool { nt := notes.find("down"); return nt != nil && nt.Device == C.Me })
	if nt := notes.find("isolated"); nt != nil {
		t.Fatal("A still has links; not isolated")
	}
	for _, x := range A.View().Graph.Nodes {
		if x.ID == C.Me && !x.Down {
			t.Fatal("view doesn't mark C down")
		}
	}
}
