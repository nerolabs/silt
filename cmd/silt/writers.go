package main

import (
	"encoding/hex"
	"fmt"
	"net"
	"strings"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/ports"
)

// openKinds are what a peer that is NOT a listed writer may send under -writers; everything
// else from it is dropped. They are the reads a joiner needs — find peers and providers,
// fetch and check pieces, sync the chain, pull witnesses, learn issuer keys, test its own
// reachability — the replies to this node's own requests, a provider record (the node keeps
// a non-writer's only for content it already knows: knownKeyFor). It is an allow-list: storing a piece, publish tokens, bond and issuer-key registration, entries, the
// credit lanes, repair claims and consensus messages are closed, and so is any kind added
// later until it is listed here.
var openKinds = func() []ports.MsgKind {
	open := []ports.MsgKind{
		ports.MsgFindNode, ports.MsgGetProviders, ports.MsgAddProvider,
		ports.MsgFetchChunk, ports.MsgHasChunk, ports.MsgChallenge,
		ports.MsgGetChain, ports.MsgGetChainHead, ports.MsgGetWitness,
		ports.MsgGetIssuerKey, ports.MsgGetCanonicalIssuers, ports.MsgGetDemandIssuerKeys,
		ports.MsgCheckReachability,
	}
	// Equivocation evidence and advisories are NOT open. Both are committed to the chain, and
	// before strict payloads both carried bytes their check did not constrain: a stranger could
	// sign two blocks of its own choosing and have the operator's validators record them forever
	// as "evidence", or pad an advisory with signatures that were skipped rather than refused.
	// The operator's own nodes still detect and record real equivocation themselves.
	// Every reply: they answer this node's own requests. The set is ports.Message.IsReply —
	// exactly the kinds the node matches against its pending requests (by RID and sender), so
	// one that answers nothing it asked is dropped there. TestOpenKindsAreExactlyTheGoldenList
	// pins the whole set, so a new kind cannot open by being classed a reply unnoticed.
	for k := ports.MsgKind(1); k != 0; k++ {
		// RepairVote counts as a reply (it answers a repair claim) but it decides a bounty
		// payout, so it stays closed to non-writers like every other credit movement.
		if (ports.Message{Kind: k}).IsReply() && k != ports.MsgRepairVote {
			open = append(open, k)
		}
	}
	// The answer to this node's own reachability check: matched by nonce, not request id, so
	// IsReply does not list it — and without it a public node would believe it is unreachable.
	return append(open, ports.MsgReachabilityReply)
}()

// bondingKinds are what a stranger needs to bond storage and take part in consensus: bond
// registration and its stacked-plot steps, the issuer-key registration a validator makes, the
// bond audit it answers, and the consensus round. On a network whose genesis closes publishing
// (TokenIssuers) they open to non-writers, because there bonding grants no way to publish: a
// token needs the named issuers' signatures, whoever proposes the block. Anywhere else they stay
// closed and pinned, because a stranger who bonds there could sign tokens for itself.
var bondingKinds = []ports.MsgKind{
	ports.MsgSubmitBondReg, ports.MsgSubmitIssuerKeyReg, ports.MsgHaveBondReg, ports.MsgSubmitBondInit,
	ports.MsgProposeBlock, ports.MsgPrepareQC, ports.MsgCommitBlock, ports.MsgRoundChange, ports.MsgRoundCert,
	ports.MsgBondChallenge,
}

// writerKinds returns the open and pinned kinds for -writers on this network. Closed publishing
// moves bondingKinds from pinned to open; storing a piece, minting a publish token, submitting
// an entry, repair and the credit lanes stay closed either way.
func writerKinds(publishingClosed bool) (open, pinned []ports.MsgKind) {
	if !publishingClosed {
		return openKinds, pinnedKinds
	}
	bonding := map[ports.MsgKind]bool{}
	for _, k := range bondingKinds {
		bonding[k] = true
	}
	open = append(append([]ports.MsgKind(nil), openKinds...), bondingKinds...)
	for _, k := range pinnedKinds {
		if !bonding[k] {
			pinned = append(pinned, k)
		}
	}
	return open, pinned
}

// pinnedKinds come only from the operator's own fixed node identities — never from a publish
// client's throwaway identity — so under -writer-ids they need a listed ID as well as a writer
// address: a bond or issuer-key registration, consensus, bond audits, repair claims and votes,
// and the credit lanes. A compromised writer host can then still publish (its throwaway
// identities are indistinguishable), but cannot act as a validator or move credit.
var pinnedKinds = []ports.MsgKind{
	ports.MsgSubmitBondReg, ports.MsgSubmitIssuerKeyReg, ports.MsgHaveBondReg, ports.MsgSubmitBondInit,
	ports.MsgProposeBlock, ports.MsgPrepareQC, ports.MsgCommitBlock, ports.MsgRoundChange, ports.MsgRoundCert,
	ports.MsgBondChallenge, ports.MsgRepairClaim, ports.MsgRepairVote,
	ports.MsgDeliveryReceipt, ports.MsgDeliveryOpen, ports.MsgDeliveryFund, ports.MsgDeliverySettle,
	ports.MsgRelayOpen, ports.MsgRelayPay, ports.MsgDemandTokenRequest,
}

// parseWriterIDs reads -writer-ids: comma-separated node IDs.
func parseWriterIDs(s string) ([]ports.NodeID, error) { return parseNodeIDList("-writer-ids", s) }

// parseNodeIDList reads a flag's comma-separated node IDs; empty is nil.
func parseNodeIDList(flagName, s string) ([]ports.NodeID, error) {
	var out []ports.NodeID
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		id, err := ports.ParseHash(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %w", flagName, f, err)
		}
		out = append(out, id)
	}
	return out, nil
}

// parseWriters reads -writers: comma-separated IPs (one address) or CIDRs. Empty is nil:
// everyone may write.
func parseWriters(s string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !strings.Contains(f, "/") {
			ip := net.ParseIP(f)
			if ip == nil {
				return nil, fmt.Errorf("-writers: %q is not an IP address or CIDR", f)
			}
			if ip.To4() != nil {
				f += "/32"
			} else {
				f += "/128"
			}
		}
		_, n, err := net.ParseCIDR(f)
		if err != nil {
			return nil, fmt.Errorf("-writers: %q: %w", f, err)
		}
		out = append(out, n)
	}
	return out, nil
}

// parseIssuerKeys reads -token-issuer-keys: ID:HEX pairs separated by commas; empty is nil.
func parseIssuerKeys(s string) (map[ports.NodeID][]byte, error) {
	out := map[ports.NodeID][]byte{}
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		ids, hexKey, ok := strings.Cut(f, ":")
		if !ok {
			return nil, fmt.Errorf("-token-issuer-keys: %q: want ID:HEX", f)
		}
		id, err := ports.ParseHash(ids)
		if err != nil {
			return nil, fmt.Errorf("-token-issuer-keys: %q: %w", ids, err)
		}
		raw, err := hex.DecodeString(hexKey)
		if err != nil {
			return nil, fmt.Errorf("-token-issuer-keys: key for %s: %w", ids, err)
		}
		if _, err := blindtoken.ParsePub(raw); err != nil {
			return nil, fmt.Errorf("-token-issuer-keys: key for %s is not a publish key: %w", ids, err)
		}
		out[id] = raw
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
