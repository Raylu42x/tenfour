package mesh

// Guards keep tenfour honest when nobody is looking:
//
//   - unread escalation: when nobody has read an urgent alert after a few
//     minutes, the sender is told, and the webhook (if set) is called
//   - watchdog: an always-on device that goes quiet raises a notice
//   - clock: devices whose clocks disagree are flagged, and membership
//     changes dated in the future are refused
//   - flood control: per-device send limits, and at most a few alarms a
//     minute however many alerts arrive
//
// Notices are local to this device and never synced. They reach a person
// through the built-in ringer, the Mac app (View.Notices) and an optional
// ntfy-compatible webhook.

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"tenfour/internal/store"
)

type Notice struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // unread | down | back | isolated | clock | flood
	Ts       int64  `json:"ts"`
	Priority string `json:"priority"`
	Title    string `json:"title"`
	Message  string `json:"message"`
	Alert    string `json:"alert,omitempty"`
	Device   string `json:"device,omitempty"`

	// What the webhook gets when the config doesn't allow alert text to
	// leave the network. Empty: same as Title/Message.
	webTitle, webMessage string
}

type guardState struct {
	notices    []Notice
	awakeSince time.Time
	lastTick   time.Time
	lastLinked time.Time
	isolated   bool
	heard      map[string]time.Time // device -> when we last got fresh presence
	heardTs    map[string]int64     // ... and its own timestamp on it
	down       map[string]time.Time // device -> last heard, when declared down
	escalated  map[string]bool
	clock      map[string]int64 // device -> its clock minus ours, ms
	clockWarn  map[string]bool
	sent       map[string][]int64 // author -> recent send times (ms)
	rings      []time.Time
	suppressed int
	refused    map[string]bool
	minute     time.Duration // one minute; tests shrink it
}

func newGuardState() guardState {
	return guardState{heard: map[string]time.Time{}, heardTs: map[string]int64{}, down: map[string]time.Time{},
		escalated: map[string]bool{}, clock: map[string]int64{}, clockWarn: map[string]bool{},
		sent: map[string][]int64{}, refused: map[string]bool{}, minute: guardMinute}
}

// guardMinute is copied into each node when it opens; tests shrink it.
var guardMinute = time.Minute

const (
	futureSlack    = 10 * time.Minute // membership entries dated further ahead are refused
	clockWarnAt    = 2 * time.Minute
	sendPerMinute  = 20
	sendPerHour    = 300
	ringsPerMinute = 6
	maxNotices     = 50
)

// raiseLocked records a notice and delivers it: locally (built-in ringer,
// or the Mac app via the view) when local is set, and to the webhook when
// web is set and one is configured.
func (n *Node) raiseLocked(nt Notice, local, web bool) {
	nt.Ts = nowMs()
	if nt.ID == "" {
		nt.ID = fmt.Sprintf("%s:%d", nt.Kind, nt.Ts)
	}
	n.logf("NOTICE [%s] %s: %s", nt.Priority, nt.Title, nt.Message)
	if local {
		n.g.notices = append(n.g.notices, nt)
		if len(n.g.notices) > maxNotices {
			n.g.notices = n.g.notices[len(n.g.notices)-maxNotices:]
		}
	}
	if n.OnNotice != nil {
		n.OnNotice(nt, local, web)
	} else if n.started {
		if local && n.ringer() == "builtin" {
			go builtinRing(nt.ID, nt.Priority, nt.Title, nt.Message, "tenfour on this device", false, "", n.Config.OnAlert)
		}
		if web && n.Config.Webhook != "" {
			t, m := nt.Title, nt.Message
			if !n.Config.WebhookText && nt.webTitle != "" {
				t, m = nt.webTitle, nt.webMessage
			}
			go postWebhook(n.Config.Webhook, t, m, nt.Priority, n.ID.DeviceName, n.logf)
		}
	}
	n.notify()
}

// postWebhook speaks the ntfy publish format (POST body = message, Title
// and Priority headers), which plenty of other services accept too.
func postWebhook(url, title, message, priority, device string, logf func(string, ...any)) {
	req, err := http.NewRequest("POST", url, strings.NewReader(message+"\n(from tenfour on "+device+")"))
	if err != nil {
		logf("webhook: %v", err)
		return
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("Title", title)
	req.Header.Set("Priority", map[string]string{"low": "2", "normal": "3", "high": "4", "critical": "5"}[priority])
	req.Header.Set("Tags", "tenfour")
	res, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		logf("webhook: %v", err)
		return
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		logf("webhook: HTTP %d", res.StatusCode)
	}
}

// Notices returns this device's recent notices, newest first.
func (n *Node) Notices() []Notice {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.noticesLocked()
}

func (n *Node) noticesLocked() []Notice {
	out := make([]Notice, len(n.g.notices))
	for i, x := range n.g.notices {
		out[len(out)-1-i] = x
	}
	return out
}

func (n *Node) guardTick() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return
	}
	n.checkUnreadLocked()
	n.watchdogLocked()
	n.floodSummaryLocked()
}

// ---------- unread escalation ----------

func sealedRecipients(e store.Entry) []string {
	sealed, _ := e.Body()["sealed"].(map[string]any)
	keys, _ := sealed["keys"].(map[string]any)
	var out []string
	for d := range keys {
		if d != e.Author() {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

func (n *Node) alertTitlePriority(e store.Entry) (title, priority string, ok bool) {
	if c := n.readAlert(e); c != nil {
		title, _ = c["title"].(string)
		priority, _ = c["priority"].(string)
		return title, priority, true
	}
	if t, ok := n.emgTitles[e.ID()]; ok {
		return t[0], t[1], true
	}
	return "", "", false
}

// checkUnreadLocked: critical alerts nobody has read after escalateMinutes
// (default 5), high ones after 3x that. The device that sent it shows a
// notice; any device that can read the alert calls the webhook if it has
// one (set it on one always-on device, e.g. the Pi).
func (n *Node) checkUnreadLocked() {
	mins := n.Config.EscalateMinutes
	if mins == 0 {
		mins = 5
	}
	if mins < 0 {
		return
	}
	now := nowMs()
	minute := n.g.minute.Milliseconds()
	for _, e := range n.st.All() {
		if e.Withheld() || e.Type() != "alert" || n.g.escalated[e.ID()] || n.mem.isRelay(e.Author()) {
			continue
		}
		mine := e.Author() == n.Me || (n.emg.cfg != nil && e.Author() == n.emg.cfg.Device)
		if !mine && n.Config.Webhook == "" {
			continue
		}
		title, pri, ok := n.alertTitlePriority(e)
		if !ok {
			continue
		}
		after := map[string]int64{"critical": 1, "high": 3}[pri] * int64(mins) * minute
		age := now - e.Int("ts")
		if after == 0 || age < after || age > after+60*minute {
			continue
		}
		if exp := e.Int("expires"); exp != 0 && now > exp {
			continue
		}
		recips := sealedRecipients(e)
		if len(recips) == 0 {
			continue
		}
		got, read := 0, 0
		for _, d := range recips {
			l := n.receiptLevel(e.ID(), d)
			if l >= 1 {
				got++
			}
			if l >= 3 {
				read++
			}
		}
		n.g.escalated[e.ID()] = true
		if read > 0 {
			continue
		}
		ago := age / minute
		n.raiseLocked(Notice{ID: "unread:" + e.ID(), Kind: "unread", Priority: "high", Alert: e.ID(),
			Title:      "Nobody has read: " + title,
			Message:    fmt.Sprintf("Your %s alert went to %d device(s) %d min ago. %d received it; nobody has read it yet.", pri, len(recips), ago, got),
			webTitle:   "Unread " + pri + " tenfour alert",
			webMessage: fmt.Sprintf("A %s alert from %s has gone unread for %d min. Open tenfour to see it.", pri, n.fromName(e.Author()), ago),
		}, mine, true)
	}
}

// ---------- watchdog ----------

// watchedLocked: config "watch" lists device names/ids ("all", "none");
// by default, devices that run Linux (servers, Pis), because laptops
// going to sleep is not news.
func (n *Node) watchedLocked(id string) bool {
	d := n.mem.Devices[id]
	if d == nil || d.Revoked || id == n.Me || n.mem.Accounts[d.Account].Role == "sender" {
		return false
	}
	if len(n.Config.Watch) > 0 {
		for _, w := range n.Config.Watch {
			if w == "all" || w == id || strings.EqualFold(w, d.Name) {
				return true
			}
		}
		return false
	}
	os, _ := n.presence[id]["os"].(string)
	return strings.HasPrefix(os, "linux/")
}

// heardLocked notes fresh, signed presence from a device.
func (n *Node) heardLocked(dev string, ts int64) {
	if ts > n.g.heardTs[dev] {
		n.g.heardTs[dev] = ts
		n.g.heard[dev] = time.Now()
	}
}

func shortDur(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	if d < 48*time.Hour {
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

func (n *Node) watchdogLocked() {
	now := time.Now()
	// A gap in our own ticks means this device was asleep: start over,
	// so waking up doesn't make everyone look dead.
	if n.g.lastTick.IsZero() || now.Sub(n.g.lastTick) > 3*guardTickEvery(n.g.minute) {
		n.g.awakeSince, n.g.lastLinked = now, now
	}
	n.g.lastTick = now
	if len(n.conns) > 0 {
		n.g.lastLinked = now
		n.g.isolated = false
	}
	for d := range n.conns {
		n.g.heard[d] = now
	}
	mins := n.Config.WatchdogMinutes
	if mins == 0 {
		mins = 30
	}
	if mins < 0 {
		return
	}
	window := time.Duration(mins) * n.g.minute
	if now.Sub(n.g.awakeSince) < window {
		return
	}
	others := 0
	for id, d := range n.mem.Devices {
		if id != n.Me && !d.Revoked && n.mem.Accounts[d.Account].Role != "sender" {
			others++
		}
	}
	if others > 0 && now.Sub(n.g.lastLinked) >= window {
		if !n.g.isolated {
			n.g.isolated = true
			n.raiseLocked(Notice{Kind: "isolated", Priority: "high", Title: "This device is cut off",
				Message: fmt.Sprintf("%s hasn't reached any other tenfour device for %s, so it won't get alerts. Check its network.", n.ID.DeviceName, shortDur(now.Sub(n.g.lastLinked)))}, true, true)
		}
		return // everyone looks down from here; that's one problem, not many
	}
	for id := range n.mem.Devices {
		if !n.watchedLocked(id) {
			delete(n.g.down, id)
			continue
		}
		last, ok := n.g.heard[id]
		if !ok {
			last = n.g.awakeSince // known device, not heard since we started
		}
		name := n.fromName(id)
		if since, isDown := n.g.down[id]; isDown {
			if now.Sub(last) < window && last.After(since) {
				delete(n.g.down, id)
				n.raiseLocked(Notice{Kind: "back", Priority: "normal", Device: id, Title: n.mem.Devices[id].Name + " is back",
					Message: fmt.Sprintf("%s is online again after %s.", name, shortDur(now.Sub(since)))}, true, true)
			}
			continue
		}
		if now.Sub(last) >= window {
			n.g.down[id] = last
			n.raiseLocked(Notice{Kind: "down", Priority: "high", Device: id, Title: n.mem.Devices[id].Name + " is offline",
				Message: fmt.Sprintf("No sign of %s for %s (last seen %s). Alerts can't reach it.", name, shortDur(now.Sub(last)), last.Format("Jan 2 15:04"))}, true, true)
		}
	}
}

// ---------- clocks ----------

// observeClockLocked: called with fresh, signed presence. Presence is
// forwarded as soon as it's made, so its timestamp minus our clock is the
// clock difference give or take network delay.
func (n *Node) observeClockLocked(dev string, ts int64) {
	if dev == n.Me {
		return
	}
	off := ts - nowMs()
	n.g.clock[dev] = off
	abs := off
	if abs < 0 {
		abs = -abs
	}
	if abs < (30 * time.Second).Milliseconds() {
		delete(n.g.clockWarn, dev)
		return
	}
	if abs < clockWarnAt.Milliseconds() || n.g.clockWarn[dev] {
		return
	}
	n.g.clockWarn[dev] = true
	dir := "ahead of"
	if off < 0 {
		dir = "behind"
	}
	name := n.fromName(dev)
	n.raiseLocked(Notice{Kind: "clock", Priority: "normal", Device: dev, Title: "Clocks disagree",
		Message: fmt.Sprintf("%s's clock is %s %s this device's. One of them is wrong. Alert times will look off, and changes to who's on the network dated more than 10 minutes ahead are refused.",
			name, shortDur(time.Duration(abs)*time.Millisecond), dir)}, true, false)
}

// ClockOffset is a device's clock minus ours (ms), if known.
func (n *Node) clockOffsetLocked(dev string) *int64 {
	if v, ok := n.g.clock[dev]; ok {
		return &v
	}
	return nil
}

// futureLocked: membership entries are ordered by their timestamps, so one
// dated in the future could jump ahead of real changes. Refuse them; they
// are offered again on the next sync, and accepted once the time comes.
func (n *Node) futureLocked(e store.Entry) bool {
	if !membershipTypes[e.Type()] || e.Int("ts") <= nowMs()+futureSlack.Milliseconds() {
		return false
	}
	if !n.g.refused[e.ID()] {
		n.g.refused[e.ID()] = true
		n.logf("refused %s from %s: dated %s in the future (check that device's clock)", e.Type(), n.fromName(e.Author()),
			shortDur(time.Duration(e.Int("ts")-nowMs())*time.Millisecond))
	}
	return true
}

// ---------- flood control ----------

// sendAllowedLocked limits how fast one device can send alerts, so a
// runaway script can't bury everyone.
func (n *Node) sendAllowedLocked(author string) error {
	now := nowMs()
	keep := n.g.sent[author][:0]
	for _, t := range n.g.sent[author] {
		if now-t < time.Hour.Milliseconds() {
			keep = append(keep, t)
		}
	}
	n.g.sent[author] = keep
	lastMin := 0
	for _, t := range keep {
		if now-t < time.Minute.Milliseconds() {
			lastMin++
		}
	}
	if lastMin >= sendPerMinute {
		return fmt.Errorf("too many alerts: at most %d a minute from one device", sendPerMinute)
	}
	if len(keep) >= sendPerHour {
		return fmt.Errorf("too many alerts: at most %d an hour from one device", sendPerHour)
	}
	return nil
}

func (n *Node) noteSentLocked(author string) { n.g.sent[author] = append(n.g.sent[author], nowMs()) }

// ringAllowedLocked: at most ringsPerMinute first-time alarms a minute.
// The rest are counted and announced together.
func (n *Node) ringAllowedLocked() bool {
	now := time.Now()
	keep := n.g.rings[:0]
	for _, t := range n.g.rings {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	n.g.rings = keep
	if len(keep) >= ringsPerMinute {
		return false
	}
	n.g.rings = append(n.g.rings, now)
	return true
}

func (n *Node) floodSummaryLocked() {
	if n.g.suppressed == 0 {
		return // at most one summary per guard tick (15 s)
	}
	k := n.g.suppressed
	n.g.suppressed = 0
	n.raiseLocked(Notice{Kind: "flood", Priority: "high", Title: fmt.Sprintf("%d more alerts", k),
		Message: fmt.Sprintf("%d more alerts arrived too fast to ring for each one. Open tenfour to see them.", k)}, true, false)
}

func guardTickEvery(minute time.Duration) time.Duration {
	if minute < time.Minute {
		return minute / 2
	}
	return 15 * time.Second
}
