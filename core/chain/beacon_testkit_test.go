package chain

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// beaconKeys is a test proposer set for the init-challenge beacon: each key's onion is a full hash
// chain from a derived secret, so a test can build any block's beacon fields as an honest proposer
// would (core/node foldBeacon does the same with checkpoints).
type beaconKeys struct {
	keys   map[ports.NodeID]*hybridsig.PrivateKey
	chains map[[36]byte][]ports.Hash
}

func newBeaconKeys(ks ...*hybridsig.PrivateKey) *beaconKeys {
	bk := &beaconKeys{keys: map[ports.NodeID]*hybridsig.PrivateKey{}, chains: map[[36]byte][]ports.Hash{}}
	for _, k := range ks {
		bk.keys[idOfKey(k)] = k
	}
	return bk
}

func idOfKey(k *hybridsig.PrivateKey) ports.NodeID { return k.NodeID() }

// onionChainOf is H^i(s) for i = 0..M, for id's generation gen.
func (bk *beaconKeys) onionChainOf(id ports.NodeID, gen uint32) []ports.Hash {
	var ck [36]byte
	copy(ck[:], id[:])
	binary.BigEndian.PutUint32(ck[32:], gen)
	if c, ok := bk.chains[ck]; ok {
		return c
	}
	x := sha256.Sum256(append([]byte("test-onion"), ck[:]...))
	out := make([]ports.Hash, OnionDepth+1)
	for i := range out {
		out[i] = x
		x = OnionStep(x)
	}
	bk.chains[ck] = out
	return out
}

// fill sets b's beacon fields for proposer id as an honest proposer would.
// Its timestamp is one window per height, so every block may open a waiting draw: tests that
// exercise the window itself stamp their own.
func (bk *beaconKeys) fill(c *Chain, b *Block, id ports.NodeID) {
	b.Reveal, b.OnionTip, b.Timestamp = nil, nil, 0
	if !c.beaconActive(b.Height) {
		return
	}
	b.Timestamp = c.BeaconTimestamp(b.Height, b.Height*drawWindow(c.cfg))
	o, ok := c.onion[id]
	if !ok || !o.Live() {
		var gen uint32
		if ok {
			gen = o.Gen + 1
		}
		tip := bk.onionChainOf(id, gen)[OnionDepth]
		b.OnionTip = &tip
		return
	}
	if d, ok := c.DesignatedProposer(b.Height, 0); ok && d == id {
		r := bk.onionChainOf(id, o.Gen)[OnionDepth-int(o.Used)-1]
		b.Reveal = &r
	}
}

// designee returns the key of the height's round-0 designee, if this set holds it.
func (bk *beaconKeys) designee(c *Chain, h uint64) (*hybridsig.PrivateKey, bool) {
	d, ok := c.DesignatedProposer(h, 0)
	if !ok {
		return nil, false
	}
	k, ok := bk.keys[d]
	return k, ok
}

// sharedBeaconKeys is one beaconKeys for the whole test binary, so a key's onion is built once.
var sharedBK = newBeaconKeys()

func sharedBeaconKeys(ks ...*hybridsig.PrivateKey) *beaconKeys {
	for _, k := range ks {
		sharedBK.keys[idOfKey(k)] = k
	}
	return sharedBK
}
