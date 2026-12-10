package mesh

import (
	"sort"
	"time"
)

// View is the read model served at /api/state. The Mac app and the kiosk
// page both render from it. Field names match the Node version's view().

type View struct {
	Events   []Event       `json:"events"`
	Me       MeView        `json:"me"`
	Accounts []AccountView `json:"accounts"`
	Alerts   []AlertView   `json:"alerts"`
	Graph    Graph         `json:"graph"`
	Linked   []string      `json:"linked"`
	Ringer   string        `json:"ringer"`
	Notices  []Notice      `json:"notices"` // this device only, newest first
}

type MeView struct {
	Device      string `json:"device"`
	DeviceName  string `json:"deviceName"`
	Account     string `json:"account"`
	AccountName string `json:"accountName"`
	Member      bool   `json:"member"`
	Admin       bool   `json:"admin"`
	Card        bool   `json:"card"`     // network has a code card
	CardFree    []int  `json:"cardFree"` // unused code numbers (1-based)
}

type NodeView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Account  string `json:"account"`
	Revoked  bool   `json:"revoked"`
	Me       bool   `json:"me"`
	LastSeen *int64 `json:"lastSeen"`
	Online   bool   `json:"online"`
	// How this device is reachable from here right now:
	// Direct is lan | tailnet | wan when we hold a link to it; otherwise
	// Route lists the devices in between (e.g. ["vps"]). Both empty = unreachable.
	Direct   string   `json:"direct,omitempty"`
	Route    []string `json:"route,omitempty"`
	Platform string   `json:"platform,omitempty"`
	Version  string   `json:"version,omitempty"`
	// ClockOffset is that device's clock minus ours in ms (from its presence).
	ClockOffset *int64 `json:"clockOffset,omitempty"`
	// Down: the watchdog has declared this device offline.
	Down bool `json:"down,omitempty"`
}

type AccountView struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Role    string      `json:"role"`
	Devices []*NodeView `json:"devices"`
}

type FromView struct {
	Device     string `json:"device"`
	DeviceName string `json:"deviceName"`
	Account    string `json:"account"`
}

type ReceiptView struct {
	Device     string `json:"device"`
	DeviceName string `json:"deviceName"`
	Account    string `json:"account"`
	Level      string `json:"level"`
}

type AlertView struct {
	ID       string        `json:"id"`
	Ts       int64         `json:"ts"`
	Expires  int64         `json:"expires"`
	Mine     bool          `json:"mine"`
	From     FromView      `json:"from"`
	Title    string        `json:"title"`
	Message  string        `json:"message"`
	Priority string        `json:"priority"`
	To       []string      `json:"to"`
	Strict   bool          `json:"strict"`
	MyLevel  string        `json:"myLevel"`
	Receipts []ReceiptView `json:"receipts"`
}

type Link struct {
	A   string `json:"a"`
	B   string `json:"b"`
	Via string `json:"via"`
}

type Graph struct {
	Nodes []*NodeView `json:"nodes"`
	Links []Link      `json:"links"`
}

type Event struct {
	Kind       string `json:"kind"`
	Ts         int64  `json:"ts"`
	Device     string `json:"device"`
	DeviceName string `json:"deviceName"`
	Account    string `json:"account"`
	By         string `json:"by,omitempty"`
}

func (n *Node) View() View {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := nowMs()
	stale := int64(3 * n.presenceEvery / time.Millisecond)
	mem := n.mem
	devName := func(d string) string {
		if x, ok := mem.Devices[d]; ok {
			return x.Name
		}
		if len(d) > 6 {
			return d[:6]
		}
		return d
	}
	acctName := func(a string) string {
		if x, ok := mem.Accounts[a]; ok {
			return x.Name
		}
		return "?"
	}

	alerts := []AlertView{}
	for _, e := range n.st.All() {
		if e.Withheld() || e.Type() != "alert" || mem.isRelay(e.Author()) {
			continue
		}
		c := n.readAlert(e)
		if c == nil {
			continue
		}
		s := func(k string) string { v, _ := c[k].(string); return v }
		sealed, _ := e.Body()["sealed"].(map[string]any)
		keys, _ := sealed["keys"].(map[string]any)
		var recips []string
		for d := range keys {
			if d != e.Author() {
				recips = append(recips, d)
			}
		}
		sort.Strings(recips)
		rv := []ReceiptView{}
		for _, d := range recips {
			rv = append(rv, ReceiptView{d, devName(d), acctName(mem.AccountOf(d)), Levels[n.receiptLevel(e.ID(), d)]})
		}
		var to []string
		if e.HasAudience() {
			for _, a := range e.Audience() {
				to = append(to, acctName(a))
			}
		}
		alerts = append(alerts, AlertView{
			ID: e.ID(), Ts: e.Int("ts"), Expires: e.Int("expires"), Mine: e.Author() == n.Me,
			From:  FromView{e.Author(), devName(e.Author()), acctName(mem.AccountOf(e.Author()))},
			Title: s("title"), Message: s("message"), Priority: s("priority"), To: to, Strict: e.Str("carry") == "audience",
			MyLevel: Levels[n.receiptLevel(e.ID(), n.Me)], Receipts: rv,
		})
	}
	sort.Slice(alerts, func(i, j int) bool { return alerts[i].Ts > alerts[j].Ts })
	if len(alerts) > 300 {
		alerts = alerts[:300]
	}

	// Who can reach whom, from our own links plus everyone's fresh presence.
	adj := map[string]map[string]bool{}
	edge := func(a, b string) {
		if adj[a] == nil {
			adj[a] = map[string]bool{}
		}
		if adj[b] == nil {
			adj[b] = map[string]bool{}
		}
		adj[a][b], adj[b][a] = true, true
	}
	for d := range n.conns {
		edge(n.Me, d)
	}
	for dev, p := range n.presence {
		if dev != n.Me && now-asInt(p["ts"]) > stale {
			continue
		}
		ls, _ := p["links"].([]any)
		for _, l := range ls {
			lm, _ := l.(map[string]any)
			if other, _ := lm["dev"].(string); other != "" {
				edge(dev, other)
			}
		}
	}
	prev := map[string]string{n.Me: ""}
	queue := []string{n.Me}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		nbrs := make([]string, 0, len(adj[cur]))
		for x := range adj[cur] {
			nbrs = append(nbrs, x)
		}
		sort.Strings(nbrs)
		for _, x := range nbrs {
			if _, seen := prev[x]; !seen && mem.IsActive(x) {
				prev[x] = cur
				queue = append(queue, x)
			}
		}
	}
	routeTo := func(dev string) []string {
		var mid []string
		for x := prev[dev]; x != "" && x != n.Me; x = prev[x] {
			mid = append([]string{devName(x)}, mid...)
		}
		return mid
	}

	nodes := []*NodeView{}
	byID := map[string]*NodeView{}
	for _, a := range mem.AccountList() {
		for _, id := range a.Devices {
			d := mem.Devices[id]
			nv := &NodeView{ID: d.ID, Name: d.Name, Account: acctName(d.Account), Revoked: d.Revoked, Me: d.ID == n.Me}
			if nv.Me {
				t := now
				nv.LastSeen, nv.Online = &t, true
			} else if p, ok := n.presence[d.ID]; ok {
				t := asInt(p["ts"])
				nv.LastSeen = &t
				nv.Online = n.conns[d.ID] != nil || now-t < stale
			} else {
				nv.Online = n.conns[d.ID] != nil
			}
			if c := n.conns[d.ID]; c != nil {
				nv.Direct = linkKind(c.RemoteIP())
			} else if _, ok := prev[d.ID]; ok && !nv.Me {
				nv.Route = routeTo(d.ID)
				nv.Online = true
			}
			if !nv.Me {
				nv.ClockOffset = n.clockOffsetLocked(d.ID)
				_, nv.Down = n.g.down[d.ID]
			}
			if p, ok := n.presence[d.ID]; ok {
				nv.Platform, _ = p["os"].(string)
				nv.Version, _ = p["ver"].(string)
			}
			nodes = append(nodes, nv)
			byID[d.ID] = nv
		}
	}
	links := []Link{}
	seen := map[string]bool{}
	for dev, p := range n.presence {
		if now-asInt(p["ts"]) > stale && dev != n.Me {
			continue
		}
		ls, _ := p["links"].([]any)
		for _, l := range ls {
			lm, _ := l.(map[string]any)
			other, _ := lm["dev"].(string)
			via, _ := lm["via"].(string)
			k := dev + "|" + other
			if other < dev {
				k = other + "|" + dev
			}
			if other != "" && !seen[k] {
				seen[k] = true
				links = append(links, Link{dev, other, via})
			}
		}
	}

	events := []Event{}
	for _, d := range mem.Devices {
		first, ok := n.st.Get(d.ID, 1)
		if !ok || first.Withheld() {
			continue
		}
		kind := "device-added"
		if first.Type() == "genesis" {
			kind = "created"
		} else if first.ID() == d.Account {
			kind = "account-joined"
		}
		events = append(events, Event{Kind: kind, Ts: first.Int("ts"), Device: d.ID, DeviceName: d.Name, Account: acctName(d.Account)})
	}
	removed := map[string]bool{}
	for _, e := range n.st.All() {
		t := e.BodyStr("device")
		if e.Withheld() || e.Type() != "revoke" || removed[t] {
			continue
		}
		if d, ok := mem.Devices[t]; ok && d.Revoked {
			removed[t] = true
			events = append(events, Event{Kind: "device-removed", Ts: e.Int("ts"), Device: t, DeviceName: devName(t),
				Account: acctName(mem.AccountOf(t)), By: acctName(mem.AccountOf(e.Author()))})
		}
	}
	sort.Slice(events, func(i, j int) bool { return events[i].Ts > events[j].Ts })

	accts := []AccountView{}
	for _, a := range mem.AccountList() {
		av := AccountView{ID: a.ID, Name: a.Name, Role: a.Role, Devices: []*NodeView{}}
		for _, d := range a.Devices {
			av.Devices = append(av.Devices, byID[d])
		}
		accts = append(accts, av)
	}
	linked := []string{}
	for d := range n.conns {
		linked = append(linked, d)
	}
	myAcct := mem.AccountOf(n.Me)
	admin := false
	if a, ok := mem.Accounts[myAcct]; ok {
		admin = a.Role == "admin"
	}
	return View{
		Events:   events,
		Me:       MeView{n.Me, n.ID.DeviceName, myAcct, acctName(myAcct), mem.IsActive(n.Me), admin, mem.HasCard(), cardFree(mem)},
		Accounts: accts, Alerts: alerts, Graph: Graph{nodes, links}, Linked: linked, Ringer: n.ringer(),
		Notices: n.noticesLocked(),
	}
}

func cardFree(m *Membership) []int {
	out := []int{}
	if m.HasCard() {
		for _, i := range m.Card.free() {
			out = append(out, i+1)
		}
	}
	return out
}
