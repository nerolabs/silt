package node

import (
	"bytes"
	"errors"
	"sort"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// THE CLOSED-PUBLISHING ENDORSEMENT, the node's two halves (the rule is core/chain endorse.go).
//
// An issuer endorses an entry with its identity key, over MsgEndorseRequest, only when it is one of
// the network's pinned token issuers and the entry is valid but for its endorsements: a valid,
// unspent token, a new root, everything ValidateEntry checks. The transport closes the request to
// non-writers (-writers), as it closes a token request, so on a closed network only the operator's
// own hosts can ask.
//
// A publisher asks the pinned issuers in ID order, keeping (accepted + in flight) at k and falling
// forward past any that refuse or fail, and attaches the k it gathered, sorted by ID: the k lowest
// answering issuer IDs.

// ErrEndorseAcquire: fewer than k issuers endorsed the entry.
var ErrEndorseAcquire = errors.New("node: could not gather enough issuer endorsements")

// answerEndorseRequest endorses the one entry msg carries, or refuses (OK=false, the reason in Data).
func (n *Node) answerEndorseRequest(from ports.NodeID, msg ports.Message) ports.Message {
	reply := ports.Message{Kind: ports.MsgEndorseReply}
	refuse := func(why string) ports.Message { reply.Data = []byte(why); return reply }
	if n.chain == nil || n.signer == nil || !n.chain.RequiresEndorsements() {
		return refuse("this node endorses nothing: no chain, or an open-publishing network")
	}
	if !n.chain.IsPinnedIssuer(n.id) {
		return refuse("this node is not one of the network's pinned token issuers")
	}
	e, err := entryDecode(msg.Data)
	if err != nil {
		return refuse("malformed entry: " + err.Error())
	}
	e.Endorsements = nil
	if err := n.chain.ValidateEntryToEndorse(e); err != nil {
		n.logf(ports.LogInfo, "endorse: refused", "from", from, "root", e.Root, "err", err)
		return refuse(err.Error())
	}
	raw, err := cbor.Marshal(chain.Endorse(n.signer, n.chain.ChainID(), e))
	if err != nil {
		return refuse(err.Error())
	}
	reply.OK, reply.Data = true, raw
	return reply
}

// AcquireEndorsements gathers k endorsements of e from issuers on the network chainID and returns e
// carrying them, sorted by issuer ID. Each endorsement is checked before it counts.
func (n *Node) AcquireEndorsements(e ports.Entry, chainID ports.Hash, issuers []ports.NodeID, k int, done func(ports.Entry, error)) {
	e.Endorsements = nil
	if k <= 0 {
		done(e, nil)
		return
	}
	order := append([]ports.NodeID(nil), issuers...)
	sort.Slice(order, func(i, j int) bool { return bytes.Compare(order[i][:], order[j][:]) < 0 })
	data := entryEncode(e)
	got := map[int]ports.Endorsement{}
	inflight, next, finished := 0, 0, false

	settle := func() {
		if finished {
			return
		}
		if len(got) >= k {
			finished = true
			idx := make([]int, 0, len(got))
			for i := range got {
				idx = append(idx, i)
			}
			sort.Ints(idx)
			out := e
			for _, i := range idx[:k] {
				out.Endorsements = append(out.Endorsements, got[i])
			}
			done(out, nil)
			return
		}
		if inflight == 0 && next >= len(order) {
			finished = true
			done(e, ErrEndorseAcquire)
		}
	}
	accept := func(i int, resp ports.Message, rerr error) {
		if rerr != nil || !resp.OK {
			n.logf(ports.LogDebug, "endorse gather leg refused", "issuer", order[i], "err", rerr, "why", string(resp.Data))
			return
		}
		var en ports.Endorsement
		if cbor.Unmarshal(resp.Data, &en) == nil && en.IssuerID == order[i] && chain.VerifyEndorsement(chainID, e, en) {
			got[i] = en
		}
	}
	var fire func()
	fire = func() {
		for !finished && len(got)+inflight < k && next < len(order) {
			i := next
			next++
			msg := ports.Message{Kind: ports.MsgEndorseRequest, Data: data}
			if order[i] == n.id {
				accept(i, n.answerEndorseRequest(n.id, msg), nil)
				continue
			}
			inflight++
			n.request(order[i], msg, func(resp ports.Message, rerr error) {
				inflight--
				accept(i, resp, rerr)
				fire()
				settle()
			})
		}
		settle()
	}
	fire()
}
