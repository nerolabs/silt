package node

import "github.com/nerolabs/silt/ports"

// Serve limits bound what a node gives away to peers that are not the operator's own: a
// per-peer rate and a per-day total. They exist so that opening a network to read-only joiners
// cannot run up an egress bill — a busy day can move terabytes, and the only other stop is an
// operator watching a budget alert. With -writers set they apply to non-writers only, so the
// operator's own fetchers (a site's gateway node) are never throttled; without it, to every
// peer. A refused fetch is answered "not found", so the fetcher moves to another holder.
type serveLimits struct {
	perPeer int64 // bytes per second per peer; 0 = no per-peer limit
	daily   int64 // bytes per UTC day across limited peers; 0 = no ceiling

	buckets   map[ports.NodeID]*serveBucket
	day       int64 // the UTC day servedDay counts
	servedDay int64
}

type serveBucket struct {
	tokens float64
	last   ports.Time
}

// maxServeBuckets bounds per-peer state; past it the stalest bucket is dropped (a peer that
// returns starts with a full bucket, which costs at most one burst).
const maxServeBuckets = 4096

// SetServeLimits sets the per-peer rate (bytes/second) and the daily ceiling (bytes); 0 turns
// either off.
func (n *Node) SetServeLimits(perPeerBytesPerSec, dailyBytes int64) {
	n.serveLim = serveLimits{perPeer: perPeerBytesPerSec, daily: dailyBytes, buckets: map[ports.NodeID]*serveBucket{}}
}

// serveAllowed reports whether to serve size bytes to from now, and charges them if so.
func (n *Node) serveAllowed(from ports.NodeID, size int64) bool {
	l := &n.serveLim
	if l.perPeer <= 0 && l.daily <= 0 {
		return true
	}
	if n.writers != nil && n.writers.IsWriter(from) {
		return true // the operator's own: never throttled
	}
	now := n.clock.Now()
	if l.daily > 0 {
		if d := int64(now) / int64(24*60*60*ports.Second); d != l.day {
			l.day, l.servedDay = d, 0
		}
		if l.servedDay+size > l.daily {
			n.Stats.ServeRefusedDaily++
			return false
		}
	}
	if l.perPeer > 0 {
		b := l.buckets[from]
		burst := float64(max(2*l.perPeer, 4<<20)) // at least one large piece fits
		if b == nil {
			if len(l.buckets) >= maxServeBuckets {
				var stale ports.NodeID
				var at ports.Time = now
				for id, x := range l.buckets {
					if x.last <= at {
						stale, at = id, x.last
					}
				}
				delete(l.buckets, stale)
			}
			b = &serveBucket{tokens: burst, last: now}
			l.buckets[from] = b
		}
		b.tokens = min(burst, b.tokens+float64(l.perPeer)*float64(now-b.last)/float64(ports.Second))
		b.last = now
		if b.tokens < float64(size) {
			n.Stats.ServeRefusedRate++
			return false
		}
		b.tokens -= float64(size)
	}
	if l.daily > 0 {
		l.servedDay += size
	}
	return true
}
