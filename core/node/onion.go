package node

// The proposer's hash onion for the init-challenge beacon (core/chain beacon.go).
//
// The secret of generation g is HMAC-SHA256(identity seed, "silt/onion/v1" ‖ g): derived, never
// stored, so it is lost or leaked only with the identity itself, and a restart recovers it with
// nothing else backed up. The chain holds the tip H^M(s) and each reveal is the previous preimage:
// after u reveals the committed value is H^(M−u)(s), and the next reveal is H^(M−u−1)(s). The node
// keeps every 256th value of the chain, so a reveal costs at most 256 hashes.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

const onionCheckpointEvery = 256

// onionChain is one generation's checkpoints: ck[i] = H^(i·256)(s).
type onionChain struct {
	gen uint32
	ck  []ports.Hash
}

// onionSecret derives generation gen's secret from the identity seed.
func onionSecret(seed []byte, gen uint32) ports.Hash {
	m := hmac.New(sha256.New, seed)
	m.Write([]byte("silt/onion/v1"))
	var g [4]byte
	binary.BigEndian.PutUint32(g[:], gen)
	m.Write(g[:])
	var out ports.Hash
	copy(out[:], m.Sum(nil))
	return out
}

func newOnionChain(seed []byte, gen uint32) *onionChain {
	x := onionSecret(seed, gen)
	oc := &onionChain{gen: gen, ck: make([]ports.Hash, 0, chain.OnionDepth/onionCheckpointEvery+1)}
	for i := 0; i <= chain.OnionDepth; i++ {
		if i%onionCheckpointEvery == 0 {
			oc.ck = append(oc.ck, x)
		}
		if i < chain.OnionDepth {
			x = chain.OnionStep(x)
		}
	}
	return oc
}

// at returns H^k(s), 0 ≤ k ≤ M.
func (oc *onionChain) at(k int) ports.Hash {
	x := oc.ck[k/onionCheckpointEvery]
	for i := 0; i < k%onionCheckpointEvery; i++ {
		x = chain.OnionStep(x)
	}
	return x
}

// tip is H^M(s), what the chain commits first.
func (oc *onionChain) tip() ports.Hash { return oc.at(chain.OnionDepth) }

// reveal is the next preimage after used reveals: H^(M−used−1)(s).
func (oc *onionChain) reveal(used uint32) ports.Hash { return oc.at(chain.OnionDepth - int(used) - 1) }

// onionFor returns this node's onion chain for generation gen, building it once per generation.
func (n *Node) onionFor(gen uint32) *onionChain {
	if n.onion == nil || n.onion.gen != gen {
		seed := n.signer.Seed()
		n.onion = newOnionChain(seed[:], gen)
	}
	return n.onion
}

// foldBeacon sets the beacon fields of a block this node proposes (core/chain beacon.go): a tip
// when it holds no live onion, its next reveal when it is the height's round-0 designee, nothing
// otherwise. A block that breaks the rule would be refused, so this is the one place it is built.
func (n *Node) foldBeacon(b *chain.Block) {
	b.Reveal, b.OnionTip, b.Timestamp = nil, nil, 0
	if n.signer == nil || !n.chain.BeaconActiveAt(b.Height) {
		return
	}
	b.Timestamp = n.chain.BeaconTimestamp(b.Height, n.nowSeconds())
	o, ok := n.chain.OnionOf(n.id)
	if !ok || !o.Live() {
		var gen uint32
		if ok {
			gen = o.Gen + 1
		}
		tip := n.onionFor(gen).tip()
		b.OnionTip = &tip
		return
	}
	if d, ok := n.chain.DesignatedProposer(b.Height, 0); !ok || d != n.id {
		return
	}
	r := n.onionFor(o.Gen).reveal(o.Used)
	if chain.OnionStep(r) != o.Last {
		// The committed onion is not this identity's derived one (a seed change): it cannot reveal,
		// so it proposes nothing as designee; its slot passes to the next round.
		n.logf(ports.LogWarn, "beacon: this node's derived onion does not match the committed one", "gen", o.Gen, "used", o.Used)
		return
	}
	b.Reveal = &r
}
