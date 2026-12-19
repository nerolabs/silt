package node

import "github.com/nerolabs/silt/ports"

// Serve limits bound what a node gives away to peers that are not the operator's own: a
// per-peer rate, a per-address rate and a per-day total. They exist so that opening a network to
// read-only joiners cannot run up an egress bill — a busy day can move terabytes, and the only
// other stop is an operator watching a budget alert. With -writers set they apply to non-writers
// only, so the operator's own fetchers (a site's gateway node) are never throttled; without it,
// to every peer.
//
// They cover every reply that carries bulk bytes: pieces (MsgFetchChunk), chain sync
// (MsgGetChain) and witnesses (MsgGetWitness). A refused piece is answered "not found", and a
// refused chain window or witness is answered OK=false; every requester treats both as "this
// peer declined" and moves to the next one, as it does for a peer that lacks the data.
//
// The per-peer bucket is keyed by node identity, which costs a stranger nothing to change; the
// per-address bucket is keyed by the address the peer's DIRECT connection comes from (an IPv4
// address or an IPv6 /64), so fresh identities from one machine share one rate. The daily total
// is the bound on egress either way.
//
// The daily total survives a restart (SetServeDayStore). Before the node serves past its saved
// reservation it saves a larger one, reaching serveDayStep further ahead; after a restart on the
// same UTC day it counts the whole reservation as served. So a restart can only make the node
// serve less that day, never more, and the store is written about 64 times a day at most.
type serveLimits struct {
	perPeer int64 // bytes per second per peer identity; 0 = no per-peer limit
	perAddr int64 // bytes per second per peer address; 0 = no per-address limit
	daily   int64 // bytes per UTC day across limited peers; 0 = no ceiling

	buckets     map[ports.NodeID]*serveBucket
	addrBuckets map[uint64]*serveBucket
	day         int64 // the UTC day servedDay counts
	servedDay   int64
	reserved    int64               // bytes saved to store as reserved for day; >= servedDay once saved
	store       ports.ServeDayStore // nil: the count lives in memory only (tests, sim)
}

// serveDayStep is how far past what is needed a saved reservation reaches: 1/64 of the ceiling,
// and at least 64 MiB, so a busy day costs about 64 small writes.
func serveDayStep(daily int64) int64 { return max(daily/64, 64<<20) }

// SetServeDayStore installs the store that carries the day's served total across restarts and
// loads it. A reservation saved earlier the same UTC day counts as served in full. A load error
// is returned for the caller to refuse the start: starting from zero is the reset this prevents.
func (n *Node) SetServeDayStore(s ports.ServeDayStore) error {
	v, ok, err := s.Load()
	if err != nil {
		return err
	}
	l := &n.serveLim
	l.store = s
	l.serveRollDay(n.clock.Now())
	if ok && v.Day == l.day {
		l.servedDay = max(l.servedDay, v.Reserved)
		l.reserved = max(l.reserved, v.Reserved)
	}
	return nil
}

// serveReserve makes the saved reservation cover servedDay+size before those bytes go out. It
// reports false when the store could not save, and the caller then refuses the reply: the
// ceiling fails closed rather than serving bytes a restart would forget.
func (n *Node) serveReserve(size int64) bool {
	l := &n.serveLim
	if l.store == nil || l.daily <= 0 {
		return true
	}
	need := l.servedDay + size
	if need <= l.reserved {
		return true
	}
	res := min(need+serveDayStep(l.daily), max(need, l.daily))
	if err := l.store.Save(ports.ServeDay{Day: l.day, Reserved: res}); err != nil {
		n.Stats.ServeReserveFailed++
		n.logf(ports.LogWarn, "serve limit: could not save the day's reservation; refusing limited replies until it saves", "err", err)
		return false
	}
	l.reserved = res
	return true
}

type serveBucket struct {
	tokens float64
	last   ports.Time
}

// maxServeBuckets bounds per-peer and per-address state; past it the stalest bucket is dropped (a
// peer that returns starts with a full bucket, which costs at most one burst).
const maxServeBuckets = 4096

// SetServeLimits sets the per-peer rate (bytes/second) and the daily ceiling (bytes); 0 turns
// either off.
func (n *Node) SetServeLimits(perPeerBytesPerSec, dailyBytes int64) {
	n.serveLim.perPeer, n.serveLim.daily = perPeerBytesPerSec, dailyBytes
	n.serveLim.buckets = map[ports.NodeID]*serveBucket{}
}

// SetAddressKeyer installs the port that says which address a peer connects from, for the
// per-address rules (the serve rate and the one-starting-commit-per-address queue rule). A peer it
// cannot place has no address.
func (n *Node) SetAddressKeyer(keys ports.PeerAddressKeyer) { n.addrKeys = keys }

// SetServeAddressRate sets the per-address rate (bytes/second; 0 turns it off) and the port that
// says which address a peer connects from. A peer the port cannot place (reached only through a
// relay, or on a loopback or link-local address) has no address bucket; its identity bucket and
// the daily total still apply. A relay's address is not its users': keying them on it would let
// one busy relayed joiner starve every other joiner behind the same relay.
func (n *Node) SetServeAddressRate(perAddrBytesPerSec int64, keys ports.PeerAddressKeyer) {
	n.serveLim.perAddr = perAddrBytesPerSec
	n.serveLim.addrBuckets = map[uint64]*serveBucket{}
	n.addrKeys = keys
}

// serveLimited reports whether from is subject to the serve limits.
func (n *Node) serveLimited(from ports.NodeID) bool {
	l := &n.serveLim
	if l.perPeer <= 0 && l.perAddr <= 0 && l.daily <= 0 {
		return false
	}
	return n.writers == nil || !n.writers.IsWriter(from) // the operator's own: never throttled
}

// serveRollDay starts a new day's count when the UTC day has changed.
func (l *serveLimits) serveRollDay(now ports.Time) {
	if d := int64(now) / int64(24*60*60*ports.Second); d != l.day {
		l.day, l.servedDay, l.reserved = d, 0, 0
	}
}

// refilled returns k's bucket in m, created full and topped up to now.
func refilled[K comparable](m map[K]*serveBucket, k K, rate int64, now ports.Time) *serveBucket {
	burst := float64(max(2*rate, 4<<20)) // at least one large piece fits
	b := m[k]
	if b == nil {
		if len(m) >= maxServeBuckets {
			var stale K
			var at ports.Time = now
			for id, x := range m {
				if x.last <= at {
					stale, at = id, x.last
				}
			}
			delete(m, stale)
		}
		b = &serveBucket{tokens: burst, last: now}
		m[k] = b
	}
	b.tokens = min(burst, b.tokens+float64(rate)*float64(now-b.last)/float64(ports.Second))
	b.last = now
	return b
}

// serveBuckets returns from's identity and address buckets, topped up to now; nil where that
// limit is off or the address is unknown.
func (n *Node) serveBuckets(from ports.NodeID, now ports.Time) (peer, addr *serveBucket) {
	l := &n.serveLim
	if l.perPeer > 0 {
		peer = refilled(l.buckets, from, l.perPeer, now)
	}
	if l.perAddr > 0 && n.addrKeys != nil {
		if k, ok := n.addrKeys.AddressKeyOf(from); ok {
			addr = refilled(l.addrBuckets, k, l.perAddr, now)
		}
	}
	return peer, addr
}

// serveAllowed reports whether to serve a piece of size bytes to from now, and charges them if
// so. A piece is served whole or not at all, so every limit must have room for all of it.
func (n *Node) serveAllowed(from ports.NodeID, size int64) bool {
	if !n.serveLimited(from) {
		return true
	}
	l := &n.serveLim
	now := n.clock.Now()
	l.serveRollDay(now)
	if l.daily > 0 && l.servedDay+size > l.daily {
		n.Stats.ServeRefusedDaily++
		return false
	}
	peer, addr := n.serveBuckets(from, now)
	if (peer != nil && peer.tokens < float64(size)) || (addr != nil && addr.tokens < float64(size)) {
		n.Stats.ServeRefusedRate++
		return false
	}
	if !n.serveReserve(size) {
		return false
	}
	n.serveCharge(from, size, true)
	return true
}

// serveReplyBudget is for a reply whose size the server chooses: a chain window or a witness. It
// reports whether to answer from now and, if so, the most bytes the answer should carry (0: no
// limit). A peer is answered only while every limit has something left; the budget is the
// smallest remainder, and is at least 1.
//
// A chain window is clamped to the budget but always carries at least one block, so it can run
// past the budget by up to one block. serveCharge then charges what was actually sent and leaves
// the bucket in debt, which the requester repays by waiting before its next window. Refusing any
// window larger than the bucket instead would refuse a large block forever, and the sync would
// never finish. The daily total can likewise overshoot by at most one reply.
//
// A currently bonded validator's sync is outside the daily total, though not outside the rates.
// On a network where strangers validate, they are not the operator's writers, and sharing the
// daily total with readers would let a busy reading day decline their sync, fail their renewals
// and reset the maturity window. A bond is priced, so this opens no free channel.
func (n *Node) serveReplyBudget(from ports.NodeID) (bool, int64) {
	if !n.serveLimited(from) {
		return true, 0
	}
	l := &n.serveLim
	now := n.clock.Now()
	l.serveRollDay(now)
	var budget int64
	tighten := func(left int64) {
		if budget == 0 || left < budget {
			budget = max(left, 1)
		}
	}
	if l.daily > 0 && !n.bondedPeer(from) {
		if l.servedDay >= l.daily {
			n.Stats.ServeRefusedDaily++
			return false, 0
		}
		if !n.serveReserve(1) {
			return false, 0
		}
		tighten(l.daily - l.servedDay)
		if l.store != nil {
			// Keep the reply inside the saved reservation; a chain window may still overrun it
			// by one block, which serveCharge then saves.
			tighten(l.reserved - l.servedDay)
		}
	}
	peer, addr := n.serveBuckets(from, now)
	for _, b := range []*serveBucket{peer, addr} {
		if b == nil {
			continue
		}
		if b.tokens < 1 {
			n.Stats.ServeRefusedRate++
			return false, 0
		}
		tighten(int64(b.tokens))
	}
	return true, budget
}

// bondedPeer reports whether from holds a committed bond on this node's chain.
func (n *Node) bondedPeer(from ports.NodeID) bool {
	return n.chain != nil && n.chain.IsBonded(from)
}

// serveSyncCharge charges a chain window or witness: against the daily total only when the
// requester is not a bonded validator (serveReplyBudget says why).
func (n *Node) serveSyncCharge(from ports.NodeID, size int64) {
	n.serveCharge(from, size, !n.bondedPeer(from))
}

// serveCharge charges size bytes served to from against every limit that applies, and against
// the daily total when daily is set. A bucket may go into debt (see serveReplyBudget).
func (n *Node) serveCharge(from ports.NodeID, size int64, daily bool) {
	if !n.serveLimited(from) {
		return
	}
	l := &n.serveLim
	now := n.clock.Now()
	l.serveRollDay(now)
	if l.daily > 0 && daily {
		l.servedDay += size
		if l.servedDay > l.reserved {
			n.serveReserve(0) // an overrun of at most one block; save it now
		}
	}
	peer, addr := n.serveBuckets(from, now)
	for _, b := range []*serveBucket{peer, addr} {
		if b != nil {
			b.tokens -= float64(size)
		}
	}
}
