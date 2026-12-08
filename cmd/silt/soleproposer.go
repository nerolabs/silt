package main

import (
	"errors"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

var (
	errSoleProposerObjective     = errors.New("stub")
	errNotTheNamedValidator      = errors.New("stub")
	errTrustedFollowerNamesNoOne = errors.New("stub")
)

func trustedSoleProposer(trusted, validator bool, self ports.NodeID, flagValue string) (ports.NodeID, error) {
	return ports.NodeID{}, nil
}

func trustedGenesisCheck(ch *chain.Chain, objective bool) error { return nil }
