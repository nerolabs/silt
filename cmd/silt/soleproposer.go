package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// A trusted network (-min-rep 0) runs exactly one validator, and its genesis names it
// (chain.Config.SoleProposer): every replica refuses a block anyone else proposed. The founder's
// validator names itself when it mints. Every other node on the network names the same validator,
// with -sole-proposer or by adopting the genesis with -join, or it mints a different genesis and
// cannot join.

var (
	errSoleProposerObjective = errors.New("consensus: REFUSING TO START — -sole-proposer names a trusted network's one validator; " +
		"an objective network's proposers are its bonded validators. Drop -sole-proposer, or run a trusted network with -min-rep 0")
	errNotTheNamedValidator = errors.New("consensus: REFUSING TO START — this trusted network's genesis names another validator, " +
		"and a trusted network runs exactly one. Run this node without -validator to follow it, or move the network to the default objective mode with -anchors")
	errTrustedFollowerNamesNoOne = errors.New("consensus: REFUSING TO START — a trusted network's genesis names its validator, and this node names none. " +
		"Join with -join to adopt the network's rules, or pass -sole-proposer with the validator's node ID")
)

// trustedSoleProposer resolves the validator a trusted node's genesis names. A trusted validator
// names itself; any other trusted node needs -sole-proposer. An objective node names no one.
func trustedSoleProposer(trusted, validator bool, self ports.NodeID, flagValue string) (ports.NodeID, error) {
	var none ports.NodeID
	flagValue = strings.TrimSpace(flagValue)
	if !trusted {
		if flagValue != "" {
			return none, errSoleProposerObjective
		}
		return none, nil
	}
	if flagValue == "" {
		if validator {
			return self, nil
		}
		return none, errTrustedFollowerNamesNoOne
	}
	id, err := ports.ParseHash(flagValue)
	if err != nil || id == none {
		return none, fmt.Errorf("-sole-proposer %q: want the validator's node ID (64 hex characters)", flagValue)
	}
	if validator && id != self {
		return none, fmt.Errorf("%w (the genesis names %s; this node is %s)", errNotTheNamedValidator, id, self)
	}
	return id, nil
}

// trustedGenesisCheck refuses a trusted node whose chain's genesis names no validator: one minted
// before the field existed, which accepts blocks from any key that reaches it.
func trustedGenesisCheck(ch *chain.Chain, objective bool) error {
	if objective || ch.Len() == 0 {
		return nil
	}
	if err := chain.TrustedGenesisNamesValidator(ch.BlockAt(0).Params); err != nil {
		return fmt.Errorf("consensus config: REFUSING TO START — %w", err)
	}
	return nil
}
