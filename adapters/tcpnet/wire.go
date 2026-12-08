package tcpnet

import (
	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/ports"
)

// envelope is the on-the-wire frame: who sent it, where to reach them,
// any addresses they can vouch for, the relay service they offer (if
// any), and the message itself.
type envelope struct {
	From     []byte            `cbor:"1,keyasint"`
	Addr     string            `cbor:"2,keyasint"`
	Contacts map[string]string `cbor:"3,keyasint,omitempty"`
	Msg      wireMsg           `cbor:"4,keyasint"`
	// Relay is the sender's own -relay service address (host:port),
	// present only while it offers one — relay discovery is first-hand
	// gossip, a node never vouches for another's relay.
	Relay string `cbor:"5,keyasint,omitempty"`
}

// wireMsg mirrors ports.Message with CBOR-friendly []byte fields. An
// adapter mirroring the port type by hand is the honest cost of keeping
// serialization concerns out of ports; a production transport would
// version this.
type wireMsg struct {
	Kind      uint8    `cbor:"1,keyasint"`
	RID       uint64   `cbor:"2,keyasint"`
	Target    []byte   `cbor:"3,keyasint,omitempty"`
	Nodes     [][]byte `cbor:"4,keyasint,omitempty"`
	Providers [][]byte `cbor:"5,keyasint,omitempty"`
	ChunkID   []byte   `cbor:"6,keyasint,omitempty"`
	Data      []byte   `cbor:"7,keyasint,omitempty"`
	Found     bool     `cbor:"8,keyasint,omitempty"`
	OK        bool     `cbor:"9,keyasint,omitempty"`
	Nonce     uint64   `cbor:"10,keyasint,omitempty"`
	// slot 11 retired (toy PoR possession tag; replaced by PoR fields 21-25)
	Proof     *wireProof `cbor:"12,keyasint,omitempty"`
	CapUsed   int64      `cbor:"13,keyasint,omitempty"`
	CapTotal  int64      `cbor:"14,keyasint,omitempty"`
	Height    uint64     `cbor:"15,keyasint,omitempty"`
	Domain    uint64     `cbor:"16,keyasint,omitempty"`
	Lease     bool       `cbor:"17,keyasint,omitempty"`
	Ephemeral bool       `cbor:"18,keyasint,omitempty"`
	BondRoot  []byte     `cbor:"19,keyasint,omitempty"`
	BondSize  int64      `cbor:"20,keyasint,omitempty"`
	// PoR challenge/proof (core/por), carried as opaque bytes.
	PorSeed []byte `cbor:"21,keyasint,omitempty"`
	// 31, not 11: field 11 is a RETIRED slot (an early proof-of-retrieval field,
	// removed later), and reusing a retired number lets an old peer's value decode
	// as this one. Wire numbers are append-only here.
	PorBase  []byte `cbor:"31,keyasint,omitempty"`
	PorCount int    `cbor:"22,keyasint,omitempty"`
	// 32 and 33, not 23 and 24: those two carried the retired aggregate
	// scheme's mu vector and sigma, and a retired number reused is an old
	// peer's value decoding as this one. Wire numbers are append-only here.
	PorOpen  [][]byte `cbor:"32,keyasint,omitempty"`
	PorPaths [][]byte `cbor:"33,keyasint,omitempty"`
	// 34: an attester could not reconstruct a digest-relayed proposal and is asking
	// for the bodies. Optional, so an old peer that never sets it is simply one that
	// never asks — and a proposer only sheds proofs for a peer it has evidence holds
	// them, so an old peer is never sent a block it would need this for.
	NeedBody bool `cbor:"34,keyasint,omitempty"`
	// 35: the answer-digests the SENDER holds, carried on MsgChainHeadReply so a
	// proposer can relay those registrations' heavy proofs to it by digest. Advisory
	// and bounded on receipt; a receiver still rebuilds only bytes matching the
	// digest the proposer signed.
	HeldRegs [][]byte `cbor:"35,keyasint,omitempty"`
	// 36: the reply window a MsgGetChain requester can receive inside its deadline.
	// Optional: an old requester omits it and is served the server's own window.
	MaxReplyBytes int64 `cbor:"36,keyasint,omitempty"`
	PorBlocks     int   `cbor:"25,keyasint,omitempty"`
	// Self-certifying provider records (H5): Provider on MsgAddProvider,
	// ProviderRecs on MsgGetProvidersReply.
	Provider     *wireProvRec  `cbor:"26,keyasint,omitempty"`
	ProviderRecs []wireProvRec `cbor:"27,keyasint,omitempty"`
	// A prepaid publish credit optionally riding a MsgTokenRequest (F4 / D3 fee
	// decoupling): the issuer spends it instead of charging the requester, so the
	// per-publish fee link is severed. Without this on the wire, an ephemeral or
	// credit-paying withdrawal only worked in the in-process sim.
	Credit *wireCredit `cbor:"28,keyasint,omitempty"`
	// Work gossip, riding beside the capacity pledge at 13/14.
	// omitempty, so a node that has served nothing and repaired nothing adds no
	// bytes; an old peer decoding a new frame ignores keys it does not know
	// (cbor.Unmarshal into a struct skips unknown keys), so this is additive.
	ServedBytes int64 `cbor:"29,keyasint,omitempty"`
	RepairsDone int64 `cbor:"30,keyasint,omitempty"`
	// Release is the sender's software release (ports.Message.Release). omitempty, so an old
	// peer's frame and a new frame with release 0 decode alike.
	Release uint32 `cbor:"37,keyasint,omitempty"`
	// 38: the committed publish keys beside a canonical issuer list (ports.Message.IssuerKeys).
	// Not omitempty: an empty list still says the network commits keys. An old peer ignores it.
	IssuerKeys *[][]byte `cbor:"38,keyasint,omitempty"`
}

// wireCredit mirrors ports.PublishCredit for the wire. Epoch is signed into the
// credit with its serial, so a credit that loses it no longer verifies.
type wireCredit struct {
	Serial []byte `cbor:"1,keyasint,omitempty"`
	Sig    []byte `cbor:"2,keyasint,omitempty"`
	Epoch  uint64 `cbor:"3,keyasint,omitempty"`
}

// wireProvRec mirrors ports.ProviderRecord with CBOR-friendly []byte fields.
type wireProvRec struct {
	Key    []byte `cbor:"1,keyasint"`
	ID     []byte `cbor:"2,keyasint"`
	PubKey []byte `cbor:"3,keyasint,omitempty"`
	Expiry int64  `cbor:"4,keyasint,omitempty"`
	Sig    []byte `cbor:"5,keyasint,omitempty"`
}

func toWireRec(r ports.ProviderRecord) wireProvRec {
	w := wireProvRec{Expiry: r.Expiry, PubKey: r.PubKey, Sig: r.Sig}
	w.Key = append([]byte(nil), r.Key[:]...)
	w.ID = append([]byte(nil), r.ID[:]...)
	return w
}

func fromWireRec(w wireProvRec) ports.ProviderRecord {
	r := ports.ProviderRecord{Expiry: w.Expiry, PubKey: w.PubKey, Sig: w.Sig}
	copy(r.Key[:], w.Key)
	copy(r.ID[:], w.ID)
	return r
}

type wireProof struct {
	Root   []byte   `cbor:"1,keyasint"`
	Index  int      `cbor:"2,keyasint"`
	Total  int      `cbor:"3,keyasint"`
	Path   [][]byte `cbor:"4,keyasint,omitempty"`
	Column int      `cbor:"5,keyasint,omitempty"`
	// 7, not 6: field 6 carried the retired aggregate scheme's per-block
	// authenticators, and a retired number reused decodes an old peer's value
	// as this one.
	LeafBytes int `cbor:"7,keyasint,omitempty"`
}

// maxHeldRegs bounds the advisory digest list a peer may report on a head reply.
// The honest list holds one entry per validator whose registration is queued, so
// this clears any plausible set by orders of magnitude while keeping an attacker's
// allocation per message flat.
const maxHeldRegs = 1024

// maxIssuerKeysOnWire bounds the committed publish keys a canonical issuer answer may carry.
const maxIssuerKeysOnWire = 256

var encMode cbor.EncMode

func init() {
	var err error
	encMode, err = cbor.CanonicalEncOptions().EncMode()
	if err != nil {
		panic(err)
	}
}

func toWire(m ports.Message) wireMsg {
	w := wireMsg{
		Kind:  uint8(m.Kind),
		RID:   m.RID,
		Found: m.Found,
		OK:    m.OK,
	}
	if m.Target != (ports.Hash{}) {
		w.Target = append([]byte(nil), m.Target[:]...)
	}
	if m.ChunkID != (ports.ChunkID{}) {
		w.ChunkID = append([]byte(nil), m.ChunkID[:]...)
	}
	w.Nodes = idsToBytes(m.Nodes)
	w.Providers = idsToBytes(m.Providers)
	for _, h := range m.HeldRegs {
		w.HeldRegs = append(w.HeldRegs, append([]byte(nil), h[:]...))
	}
	if m.IssuerKeys != nil {
		keys := make([][]byte, len(m.IssuerKeys))
		copy(keys, m.IssuerKeys)
		w.IssuerKeys = &keys
	}
	if m.Provider != nil {
		r := toWireRec(*m.Provider)
		w.Provider = &r
	}
	if len(m.ProviderRecs) > 0 {
		w.ProviderRecs = make([]wireProvRec, len(m.ProviderRecs))
		for i, r := range m.ProviderRecs {
			w.ProviderRecs[i] = toWireRec(r)
		}
	}
	if m.Credit != nil {
		w.Credit = &wireCredit{
			Serial: append([]byte(nil), m.Credit.Serial...),
			Sig:    append([]byte(nil), m.Credit.Sig...),
			Epoch:  m.Credit.Epoch,
		}
	}
	if len(m.Data) > 0 {
		w.Data = append([]byte(nil), m.Data...)
	}
	w.Nonce = m.Nonce
	w.CapUsed, w.CapTotal = m.CapUsed, m.CapTotal
	w.ServedBytes, w.RepairsDone = m.ServedBytes, m.RepairsDone
	w.Height = m.Height
	w.MaxReplyBytes = m.MaxReplyBytes
	w.Domain = m.Domain
	w.Release = m.Release
	w.Lease = m.Lease
	w.Ephemeral = m.Ephemeral
	w.BondSize = m.BondSize
	if m.BondRoot != (ports.Hash{}) {
		w.BondRoot = append([]byte(nil), m.BondRoot[:]...)
	}
	w.PorSeed = m.PorSeed
	w.PorBase = m.PorBase
	w.PorCount = m.PorCount
	w.NeedBody = m.NeedBody
	w.PorOpen = cloneChunks(m.PorOpen)
	w.PorPaths = cloneChunks(m.PorPaths)
	w.PorBlocks = m.PorBlocks
	if m.Proof != nil {
		w.Proof = &wireProof{
			Root:      append([]byte(nil), m.Proof.Root[:]...),
			Index:     m.Proof.Index,
			Total:     m.Proof.Total,
			Path:      idsToBytes(m.Proof.Path),
			Column:    m.Proof.Column,
			LeafBytes: m.Proof.LeafBytes,
		}
	}
	return w
}

// cloneChunks deep-copies a slice of byte slices (opened leaves and their
// paths) so the wire form never aliases the caller's buffers.
func cloneChunks(in [][]byte) [][]byte {
	if len(in) == 0 {
		return nil
	}
	out := make([][]byte, len(in))
	for i, b := range in {
		out[i] = append([]byte(nil), b...)
	}
	return out
}

func fromWire(w wireMsg) ports.Message {
	m := ports.Message{
		Kind:  ports.MsgKind(w.Kind),
		RID:   w.RID,
		Found: w.Found,
		OK:    w.OK,
		Data:  w.Data,
	}
	copy(m.Target[:], w.Target)
	copy(m.ChunkID[:], w.ChunkID)
	m.Nodes = bytesToIDs(w.Nodes)
	m.Providers = bytesToIDs(w.Providers)
	// BOUNDED ON RECEIPT, because this list arrives from a peer and nothing in the
	// protocol makes it small. A malicious sender offering a million digests would
	// otherwise buy an allocation for the price of one message. The cap is generous
	// against any honest validator set — the queue it reports holds one slot per
	// validator — and a sender past it simply has the excess ignored rather than
	// the message refused, because the digests are advisory: losing them costs a
	// carried proof, never correctness.
	// The committed publish keys beside a canonical issuer list: bounded like the list itself (a
	// validator serves at most a few dozen). Over the bound the field arrives empty, never absent,
	// so the receiver's alignment check refuses the answer: an absent field would read as "this
	// network commits no keys" and let the publisher blind against served ones.
	if w.IssuerKeys != nil {
		m.IssuerKeys = [][]byte{}
		if len(*w.IssuerKeys) <= maxIssuerKeysOnWire {
			m.IssuerKeys = append(m.IssuerKeys, (*w.IssuerKeys)...)
		}
	}
	if n := len(w.HeldRegs); n > 0 {
		if n > maxHeldRegs {
			n = maxHeldRegs
		}
		m.HeldRegs = make([]ports.Hash, 0, n)
		for _, b := range w.HeldRegs[:n] {
			var h ports.Hash
			if len(b) != len(h) {
				continue // a wrong-sized entry is not a digest; drop it, keep the rest
			}
			copy(h[:], b)
			m.HeldRegs = append(m.HeldRegs, h)
		}
	}
	if w.Provider != nil {
		r := fromWireRec(*w.Provider)
		m.Provider = &r
	}
	if len(w.ProviderRecs) > 0 {
		m.ProviderRecs = make([]ports.ProviderRecord, len(w.ProviderRecs))
		for i, r := range w.ProviderRecs {
			m.ProviderRecs[i] = fromWireRec(r)
		}
	}
	if w.Credit != nil {
		m.Credit = &ports.PublishCredit{
			Serial: append([]byte(nil), w.Credit.Serial...),
			Sig:    append([]byte(nil), w.Credit.Sig...),
			Epoch:  w.Credit.Epoch,
		}
	}
	m.Nonce = w.Nonce
	m.CapUsed, m.CapTotal = w.CapUsed, w.CapTotal
	m.ServedBytes, m.RepairsDone = w.ServedBytes, w.RepairsDone
	m.Height = w.Height
	m.MaxReplyBytes = w.MaxReplyBytes
	m.Domain = w.Domain
	m.Release = w.Release
	m.Lease = w.Lease
	m.Ephemeral = w.Ephemeral
	m.BondSize = w.BondSize
	copy(m.BondRoot[:], w.BondRoot)
	m.PorSeed = w.PorSeed
	m.PorBase = w.PorBase
	m.PorCount = w.PorCount
	m.NeedBody = w.NeedBody
	m.PorOpen = cloneChunks(w.PorOpen)
	m.PorPaths = cloneChunks(w.PorPaths)
	m.PorBlocks = w.PorBlocks
	if w.Proof != nil {
		p := ports.StorageProof{Index: w.Proof.Index, Total: w.Proof.Total, Path: bytesToIDs(w.Proof.Path), Column: w.Proof.Column, LeafBytes: w.Proof.LeafBytes}
		copy(p.Root[:], w.Proof.Root)
		m.Proof = &p
	}
	return m
}

func idsToBytes(ids []ports.NodeID) [][]byte {
	if len(ids) == 0 {
		return nil
	}
	out := make([][]byte, len(ids))
	for i, id := range ids {
		out[i] = append([]byte(nil), id[:]...)
	}
	return out
}

func bytesToIDs(raw [][]byte) []ports.NodeID {
	if len(raw) == 0 {
		return nil
	}
	out := make([]ports.NodeID, len(raw))
	for i, b := range raw {
		copy(out[i][:], b)
	}
	return out
}
