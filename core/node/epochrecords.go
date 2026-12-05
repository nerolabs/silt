package node

import (
	"sort"

	"github.com/fxamacker/cbor/v2"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// EPOCH-HANDOFF RECORDS (deploy/lightclient/DESIGN.md, phase 2).
//
// After the hand-off a block commits by more than two thirds of the weight frozen at the last epoch
// boundary, and that frozen set lives in state. A light client proves it against the boundary
// block's state root, but providers keep witnesses only for their last few heads. So each node,
// as it commits a boundary block past the hand-off, records what a client needs about it while the
// witnesses are still at hand: the block with its certificate, the frozen set's members, and a
// proof of the set digest, of each member's weight and of the hand-off latch. The record is
// verified by the client against the block, never trusted; a node that lies in one stalls a
// client, which asks another provider.

// epochRecordWire is one boundary's record.
type epochRecordWire struct {
	Block   []byte         `cbor:"1,keyasint"` // the boundary block, its precommits in Atts
	Members []ports.NodeID `cbor:"2,keyasint"`
	Digest  leafWire       `cbor:"3,keyasint"`
	Weights []leafWire     `cbor:"4,keyasint"` // aligned with Members
	HandOff leafWire       `cbor:"5,keyasint"` // the hand-off latch, set
	// Parent is the block before the boundary (authenticated by the boundary's Prev) and
	// ParentHandOff the hand-off latch proven against ITS state root. For the first boundary
	// after the hand-off the latch there is unset: that is what proves this record IS the
	// hand-off boundary, the one block past the shed that the anchors may commit.
	Parent        []byte   `cbor:"6,keyasint,omitempty"`
	ParentHandOff leafWire `cbor:"7,keyasint,omitempty"`
	// Keys are the members' frozen keys (epochKey), aligned with Members and proven against the
	// boundary's own state root: the keys the next epoch's certificates name by id.
	Keys []leafWire `cbor:"8,keyasint,omitempty"`
	// CertSigners are the signers the boundary block's own certificate names by id, and CertKeys
	// their frozen keys proven against the PARENT's state root (the set the boundary was validated
	// in). A client that verifies the boundary under the launch rule has no earlier record to take
	// them from.
	CertSigners []ports.NodeID `cbor:"9,keyasint,omitempty"`
	CertKeys    []leafWire     `cbor:"10,keyasint,omitempty"`
}

type leafWire struct {
	Value []byte `cbor:"1,keyasint"`
	Proof []byte `cbor:"2,keyasint"`
}

// epochRecordsMaxReply bounds one served batch of records.
const epochRecordsMaxReply = 8 << 20

// SetEpochRecordStore wires durable storage for epoch records and loads the ones already kept.
func (n *Node) SetEpochRecordStore(s ports.EpochRecordStore) error {
	recs, err := s.EpochRecords()
	if err != nil {
		return err
	}
	n.epochRecordStore = s
	if n.epochRecords == nil {
		n.epochRecords = map[uint64][]byte{}
	}
	for h, r := range recs {
		n.epochRecords[h] = r
	}
	return nil
}

// recordEpochBoundary builds the head's record when the head is a boundary block past the
// hand-off. It runs where every commit path retains the head for witness serving.
func (n *Node) recordEpochBoundary() {
	if n.chain == nil || !n.chain.HandedOff() {
		return
	}
	eb := n.chain.EpochBlocks()
	head, next := n.chain.Head()
	if eb == 0 || next == 0 {
		return
	}
	h := next - 1
	if h%eb != 0 {
		return
	}
	if _, have := n.epochRecords[h]; have {
		return
	}
	p, ok := n.witnessProviders.For(n.chain, head)
	if !ok {
		return
	}
	leaf := func(key []byte) (leafWire, bool) {
		v, w, ok := p.Leaf(key)
		if !ok {
			return leafWire{}, false
		}
		pf, err := w.MarshalBinary()
		if err != nil {
			return leafWire{}, false
		}
		return leafWire{Value: v, Proof: pf}, true
	}
	members, ok := p.Members(chain.LightEpochSetDigestTag)
	if !ok || len(members) == 0 {
		return
	}
	rec := epochRecordWire{Members: members}
	if rec.Digest, ok = leaf(chain.LightEpochSetDigestKey()); !ok {
		return
	}
	for _, id := range members {
		lw, ok := leaf(chain.LightEpochSetMemberKey(id))
		if !ok {
			return
		}
		rec.Weights = append(rec.Weights, lw)
		kw, ok := leaf(chain.LightFrozenKeyKey(id))
		if !ok {
			return
		}
		rec.Keys = append(rec.Keys, kw)
	}
	if rec.HandOff, ok = leaf(chain.LightHandOffKeyFor(eb, n.chain.Objective())); !ok {
		return
	}
	b := n.chain.BlockAt(h)
	shed := b.Prune() // a v5 block keeps its hash without its heavy proofs; a record needs no plot
	rec.Block = chain.Encode(&shed)
	if h > 0 {
		if pp, ok := n.witnessProviders.For(n.chain, b.Prev); ok {
			if v, w, ok := pp.Leaf(chain.LightHandOffKeyFor(eb, n.chain.Objective())); ok {
				if pf, err := w.MarshalBinary(); err == nil {
					parent := n.chain.BlockAt(h - 1).Prune()
					rec.Parent = chain.Encode(&parent)
					rec.ParentHandOff = leafWire{Value: v, Proof: pf}
				}
			}
			for _, id := range chain.LightBySignerIDs(shed.Atts) {
				v, w, ok := pp.Leaf(chain.LightFrozenKeyKey(id))
				pf, err := w.MarshalBinary()
				if !ok || err != nil {
					rec.CertSigners, rec.CertKeys = nil, nil
					break
				}
				rec.CertSigners = append(rec.CertSigners, id)
				rec.CertKeys = append(rec.CertKeys, leafWire{Value: v, Proof: pf})
			}
		}
	}
	raw, err := cbor.Marshal(rec)
	if err != nil {
		return
	}
	if n.epochRecords == nil {
		n.epochRecords = map[uint64][]byte{}
	}
	n.epochRecords[h] = raw
	if n.epochRecordStore != nil {
		if err := n.epochRecordStore.PutEpochRecord(h, raw); err != nil {
			n.logf(ports.LogWarn, "epoch record: could not persist", "height", h, "err", err)
		}
	}
}

// epochRecordsFrom returns the records at heights >= from, in order, within the reply bound.
func (n *Node) epochRecordsFrom(from uint64) [][]byte {
	hs := make([]uint64, 0, len(n.epochRecords))
	for h := range n.epochRecords {
		if h >= from {
			hs = append(hs, h)
		}
	}
	sort.Slice(hs, func(i, j int) bool { return hs[i] < hs[j] })
	var out [][]byte
	total := 0
	for _, h := range hs {
		r := n.epochRecords[h]
		if len(out) > 0 && total+len(r) > epochRecordsMaxReply {
			break
		}
		out = append(out, r)
		total += len(r)
	}
	return out
}
