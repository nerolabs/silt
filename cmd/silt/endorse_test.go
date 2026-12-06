package main

import (
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// TestAnEndorseRequestIsAWrite: under -writers the endorse request is closed to non-writers on every
// network, as a token request is, and not pinned to the operator's fixed identities, because a
// publish client's throwaway identity asks for it. Control: the reply is open, as every reply is.
func TestAnEndorseRequestIsAWrite(t *testing.T) {
	for _, closed := range []bool{false, true} {
		open, pinned := writerKinds(closed)
		for _, k := range open {
			if k == ports.MsgEndorseRequest {
				t.Fatalf("closed publishing %v: a non-writer must not be able to ask for an endorsement", closed)
			}
		}
		for _, k := range pinned {
			if k == ports.MsgEndorseRequest {
				t.Fatalf("closed publishing %v: a publish client's identity must be able to ask", closed)
			}
		}
		replyOpen := false
		for _, k := range open {
			replyOpen = replyOpen || k == ports.MsgEndorseReply
		}
		if !replyOpen {
			t.Fatalf("closed publishing %v: control: the endorse reply must be open", closed)
		}
	}
}

// TestThePublisherReadsItsEndorsersFromTheGenesis: on a network whose genesis pins its issuers'
// keys, the publisher gathers from exactly the pinned issuers, under the genesis hash; on an open
// network it gathers nothing (the control).
func TestThePublisherReadsItsEndorsersFromTheGenesis(t *testing.T) {
	a, b, c := ports.HashBytes([]byte("a")), ports.HashBytes([]byte("b")), ports.HashBytes([]byte("c"))
	id := ports.HashBytes([]byte("genesis"))
	closed := &ephemeral{networkOK: true, network: node.PeerNetwork{ID: id, Genesis: chain.Block{Params: &chain.ConsensusParams{
		TokenIssuers:    []ports.NodeID{a, b, c},
		TokenIssuerKeys: []chain.TokenIssuerKey{{ID: a, Pub: []byte{1}}, {ID: c, Pub: []byte{1}}},
	}}}}
	issuers, chainID, req := genesisEndorsers(closed)
	if !req || chainID != id || len(issuers) != 2 || issuers[0] != a || issuers[1] != c {
		t.Fatalf("a closed network's endorsers are its pinned issuers under its genesis hash: %v %v %v", issuers, chainID, req)
	}
	open := &ephemeral{networkOK: true, network: node.PeerNetwork{ID: id, Genesis: chain.Block{Params: &chain.ConsensusParams{}}}}
	if _, _, req := genesisEndorsers(open); req {
		t.Fatal("control: an open network asks for no endorsements")
	}
}

// TestSiltIDPrintsTheTokenIssuerID: `silt id -publish-key` prints the ID -token-issuers takes, the
// hash of the identity's hybrid key, beside the publish key.
func TestSiltIDPrintsTheTokenIssuerID(t *testing.T) {
	dir := t.TempDir()
	out := captureStdout(t, func() {
		if err := cmdID([]string{"-store", dir, "-publish-key"}); err != nil {
			t.Fatal(err)
		}
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[len(lines)-1], "token-issuer: "+lines[0]) {
		t.Fatalf("silt id -publish-key must print token-issuer: <the node ID>:\n%s", out)
	}
}
