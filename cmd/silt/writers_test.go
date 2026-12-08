package main

import (
	"sort"
	"strings"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// TestOpenKindsAreExactlyTheGoldenList pins what a non-writer may send under -writers. The
// set is partly derived (every reply), so a message kind added later could otherwise open
// silently by being classed a reply; this list must be edited, on purpose, for it to open.
func TestOpenKindsAreExactlyTheGoldenList(t *testing.T) {
	golden := []string{
		// reads a joiner needs
		"FindNode", "GetProviders", "AddProvider", "FetchChunk", "HasChunk", "Challenge",
		"GetChain", "GetChainHead", "GetWitness", "GetIssuerKey", "GetCanonicalIssuers",
		"GetDemandIssuerKeys", "CheckReachability",
		// replies to this node's own requests
		"AddProviderAck", "AttestReply", "BondReply", "CanonicalIssuersReply", "ChainHeadReply",
		"ChainReply", "ChallengeReply", "CommitAck", "DeliveryFundAck", "DeliveryOpenAck",
		"DeliveryReceiptAck", "DeliverySettleAck", "DemandIssuerKeysReply", "DemandTokenReply", "EndorseReply",
		"FetchChunkReply", "FindNodeReply", "GetProvidersReply", "HasChunkReply", "IssuerKeyReply",
		"PrecommitReply", "ReachabilityReply", "RelayOpenAck", "RelayPayAck", "RoundCertAck",
		"RoundChangeAck", "StoreChunkAck", "SubmitBondInitAck", "SubmitBondRegAck", "SubmitEntryAck",
		"SubmitIssuerKeyRegAck", "SubmitSlashAck", "TokenReply", "WitnessReply",
	}
	var got []string
	for _, k := range openKinds {
		got = append(got, k.String())
	}
	sort.Strings(golden)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(golden, ",") {
		t.Fatalf("openKinds changed.\n got: %v\nwant: %v\nA kind opened to non-writers must be added to this list on purpose.", got, golden)
	}
	for _, closed := range []string{"SubmitSlash", "SubmitAdvisory", "StoreChunk", "TokenRequest", "SubmitBondReg", "SubmitBondInit", "SubmitIssuerKeyReg", "SubmitEntry", "RepairClaim", "RepairVote", "DeliveryFund", "ProposeBlock"} {
		for _, g := range got {
			if g == closed {
				t.Fatalf("%s is open to non-writers", closed)
			}
		}
	}
}

// TestClosedPublishingOpensBondingOnly pins the other posture: on a network whose genesis names
// its token issuers, a non-writer may also bond and take part in consensus, and nothing else
// opens. Storing a piece, minting a token, submitting an entry, repair and credit stay closed.
func TestClosedPublishingOpensBondingOnly(t *testing.T) {
	open, pinned := writerKinds(true)
	has := func(ks []ports.MsgKind, name string) bool {
		for _, k := range ks {
			if k.String() == name {
				return true
			}
		}
		return false
	}
	base := map[string]bool{}
	for _, k := range openKinds {
		base[k.String()] = true
	}
	var added []string
	for _, k := range open {
		if !base[k.String()] {
			added = append(added, k.String())
		}
	}
	sort.Strings(added)
	want := []string{"BondChallenge", "CommitBlock", "HaveBondReg", "PrepareQC", "ProposeBlock", "RoundCert", "RoundChange", "SubmitBondInit", "SubmitBondReg", "SubmitIssuerKeyReg"}
	if strings.Join(added, ",") != strings.Join(want, ",") {
		t.Fatalf("closed publishing opened %v, want exactly %v", added, want)
	}
	for _, closed := range []string{"StoreChunk", "TokenRequest", "SubmitEntry", "RepairClaim", "RepairVote", "DeliveryOpen", "DeliveryFund", "DeliverySettle", "RelayOpen", "RelayPay", "DemandTokenRequest"} {
		if has(open, closed) {
			t.Fatalf("%s is open to non-writers on a closed-publishing network", closed)
		}
	}
	for _, k := range bondingKinds {
		if has(pinned, k.String()) {
			t.Fatalf("%s is still pinned to the operator's identities", k)
		}
	}
	for _, still := range []string{"RepairClaim", "RepairVote", "DeliverySettle", "DemandTokenRequest"} {
		if !has(pinned, still) {
			t.Fatalf("%s lost its pin", still)
		}
	}
	if o, p := writerKinds(false); len(o) != len(openKinds) || len(p) != len(pinnedKinds) {
		t.Fatal("open publishing must keep today's gate exactly")
	}
}

func TestParseIssuerKeys(t *testing.T) {
	if m, err := parseIssuerKeys(""); err != nil || m != nil {
		t.Fatalf("empty: %v %v", m, err)
	}
	if _, err := parseIssuerKeys("nothex:00"); err == nil {
		t.Fatal("a bad id must be refused")
	}
	if _, err := parseIssuerKeys("0101010101010101010101010101010101010101010101010101010101010101:00ff"); err == nil {
		t.Fatal("bytes that are not a publish key must be refused")
	}
}
