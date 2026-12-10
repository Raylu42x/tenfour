package mesh

// Pruning keeps logs from growing forever. Once an alert has expired, and
// after a grace period, it is replaced by a ~150-byte stub that keeps its
// place in the author's hash chain; its receipts go the same way. Join,
// invite, removal and code-card entries are never pruned, nor anything a
// device wrote first (its keys).

import (
	"sort"
	"time"

	"tenfour/internal/store"
	"tenfour/internal/wire"
)

const (
	keepShort = 7 * 24 * time.Hour  // low and normal alerts, and alerts this device can't read
	keepLong  = 90 * 24 * time.Hour // high and critical alerts
	maxLife   = 30 * 24 * time.Hour // expiry counts as at most 30 days after sending
)

func endOf(e store.Entry) int64 {
	end := e.Int("ts") + maxLife.Milliseconds()
	if exp := e.Int("expires"); exp != 0 && exp < end {
		end = exp
	}
	return end
}

func (n *Node) pruneOnce() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.stopped {
		return 0
	}
	return n.pruneLocked(nowMs())
}

func (n *Node) pruneLocked(now int64) int {
	all := n.st.All()
	var drop []store.Entry
	gone := map[string]bool{}
	type cand struct {
		e   store.Entry
		end int64
	}
	var early []cand // expired, still in grace: dropped first if the log is too big
	for _, e := range all {
		if e.Withheld() || e.Seq() == 1 || e.Type() != "alert" {
			continue
		}
		end := endOf(e)
		if now < end {
			continue
		}
		grace := keepShort
		if c := n.readAlert(e); c != nil && (c["priority"] == "high" || c["priority"] == "critical") {
			grace = keepLong
		}
		if now >= end+grace.Milliseconds() {
			drop = append(drop, e)
			gone[e.ID()] = true
		} else {
			early = append(early, cand{e, end})
		}
	}
	limit := int64(n.Config.MaxLogMB)
	if limit <= 0 {
		limit = 50
	}
	limit <<= 20
	if over := n.st.Bytes() - limit; over > 0 && len(early) > 0 {
		sort.Slice(early, func(i, j int) bool { return early[i].end < early[j].end })
		for _, c := range early {
			if over <= 0 {
				break
			}
			drop = append(drop, c.e)
			gone[c.e.ID()] = true
			over -= int64(len(wire.Marshal(c.e))) - 150
		}
	}
	for _, e := range all {
		if e.Withheld() || e.Seq() == 1 || e.Type() != "receipt" {
			continue
		}
		aid := e.BodyStr("alert")
		a, ok := n.st.ByID(aid)
		if gone[aid] || ((!ok || a.Withheld()) && now >= endOf(e)+keepShort.Milliseconds()) {
			drop = append(drop, e)
		}
	}
	if len(drop) == 0 {
		return 0
	}
	for id := range gone {
		delete(n.receipts, id)
		delete(n.decrypted, id)
		delete(n.lastRing, id)
		delete(n.emgTitles, id)
		delete(n.g.escalated, id)
	}
	count := n.st.Prune(drop)
	n.logf("pruned %d old entries (log now %d KB)", count, n.st.Bytes()>>10)
	n.notify()
	return count
}
