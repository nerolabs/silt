package node

import (
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// OtherValidator is what a trusted validator has seen of another validator on its network.
//
// A trusted network (-min-rep 0) runs exactly one validator, and its genesis names it: every
// replica refuses a block proposed by anyone else (chain.ForeignProposerError). Another key
// proposing means someone is running a second validator, or trying to take the network over, so
// the refusal must not be silent: the node counts it, logs it and shows it on its status. Only a block whose own
// checks passed is counted (it chains to this replica and its proposer signature verifies), so a
// forged block names no one. Nothing here stops the node: a peer that could stop a trusted
// validator by sending it a block would have a remote kill switch.
type OtherValidator struct {
	Count  int    `json:"count"`  // blocks from another validator refused since start
	ID     string `json:"id"`     // the most recent one's proposer, hex
	Height uint64 `json:"height"` // the height it claims
	Via    string `json:"via"`    // the path it arrived on
}

// OtherValidator reports the other validator this trusted validator has refused blocks from.
func (n *Node) OtherValidator() OtherValidator { return n.otherValidator }

// SetOnOtherValidator registers fn, called when a refusal is logged (rate-limited like the log).
func (n *Node) SetOnOtherValidator(fn func(OtherValidator)) { n.onOtherValidator = fn }

// noteOtherValidator records err if it is a block from another validator on a trusted replica,
// and reports whether it was. It logs on the 1st, 2nd, 4th, 8th ... refusal, so a peer that keeps
// sending blocks cannot flood the log while the line keeps returning for as long as it persists.
func (n *Node) noteOtherValidator(err error, via string) bool {
	var fe *chain.ForeignProposerError
	if !errors.As(err, &fe) {
		return false
	}
	n.Stats.OtherValidatorBlocks++
	c := n.Stats.OtherValidatorBlocks
	n.otherValidator = OtherValidator{Count: c, ID: fmt.Sprintf("%x", fe.Proposer[:]), Height: fe.Height, Via: via}
	if c&(c-1) != 0 {
		return true
	}
	n.logf(ports.LogError, "another validator is proposing on this network; trusted mode runs one validator — its block is refused and this chain is unchanged",
		"other", fe.Proposer, "height", fe.Height, "via", via, "refused", c,
		"action", "stop the other validator, or move the network to the default objective mode with -anchors")
	if n.onOtherValidator != nil {
		n.onOtherValidator(n.otherValidator)
	}
	return true
}
