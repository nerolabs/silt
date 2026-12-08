package node

// A node that does not hold its network's chain (a CLI client, a joiner before it has synced)
// learns which network it is on from a peer: block 0, the genesis, commits the network's name and
// consensus rules, and its hash IS the network's identity. FetchNetworkIdentity asks peers in turn
// for block 0 and returns that block, its hash and the rendered identity, "name [tag] (genesis
// hash)" (chain.NetworkIdentityOf: the name never travels without its tag).
//
// What it proves: that this peer serves a chain whose genesis is this block. It cannot prove the
// peer is on the network the user meant; a caller that knows the network's genesis hash (a link's
// tag, a -network pin) compares it.

import (
	"errors"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// genesisReplyBytes bounds the reply: the genesis carries the founding manifesto and the consensus
// parameters, not bulk data.
const genesisReplyBytes = 1 << 20

// ErrNoGenesis: no peer served a genesis block.
var ErrNoGenesis = errors.New("node: no peer served the network's genesis block")

// PeerNetwork is a network as a node learned it from a peer: its genesis, identity and name.
type PeerNetwork struct {
	Genesis chain.Block
	ID      ports.Hash // the genesis hash: the network's identity
	Name    string     // the committed name ("" if the genesis commits none)
	Display string     // chain.NetworkIdentityOf(Name, ID): how every surface shows it
}

// FetchNetworkIdentity asks peers, in order, for the network's genesis block.
func (n *Node) FetchNetworkIdentity(peers []ports.NodeID, done func(PeerNetwork, error)) {
	var try func(i int)
	try = func(i int) {
		if i >= len(peers) {
			done(PeerNetwork{}, ErrNoGenesis)
			return
		}
		n.request(peers[i], ports.Message{Kind: ports.MsgGetChain, Height: 0, MaxReplyBytes: genesisReplyBytes},
			func(resp ports.Message, err error) {
				if err != nil || !resp.OK {
					try(i + 1)
					return
				}
				blocks, derr := chain.DecodeBlocks(resp.Data)
				if derr != nil || len(blocks) == 0 || blocks[0].Height != 0 {
					try(i + 1)
					return
				}
				g := blocks[0]
				// The body's own hash: a genesis served marked pruned declares its hash, and a peer
				// could pair a real network's identity with rules of its own choosing.
				id, herr := g.VerifiedHash()
				if herr != nil {
					try(i + 1)
					return
				}
				name := ""
				if g.Params != nil {
					name = g.Params.NetworkName
				}
				done(PeerNetwork{Genesis: g, ID: id, Name: name, Display: chain.NetworkIdentityOf(name, id)}, nil)
			})
	}
	try(0)
}
