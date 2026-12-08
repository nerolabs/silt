package chain

import (
	"crypto/rand"
	"crypto/rsa"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/ports"
)

// otherNet is a second network that holds the same issuer keys as testNet.
var otherNet = ports.HashBytes([]byte("another network, same keys"))

// oneSigToken is a one-signature token by signer under key k, minted for network net.
func oneSigToken(t *testing.T, net ports.Hash, signer ports.NodeID, k *rsa.PrivateKey) ports.PublishToken {
	t.Helper()
	rng := mrand.New(mrand.NewSource(int64(net[0])))
	serial, _ := blindtoken.NewSerial(rng)
	iss := blindtoken.NewIssuer(rand.Reader, k)
	blinded, secret, err := blindtoken.Blind(rng, iss.Public(), net, serial)
	if err != nil {
		t.Fatal(err)
	}
	bs, err := iss.Issue(net, func() error { return nil }, blinded)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := blindtoken.Unblind(iss.Public(), net, serial, bs, secret)
	if err != nil {
		t.Fatal(err)
	}
	return ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: signer, Sig: sig}}}
}

// TestATokenFromAnotherNetworkIsRefusedByEveryTokenRule: each of the three token rules (keys fetched
// on a network without strict payloads or with them, keys pinned in a closed genesis) accepts a token
// minted for its own network and refuses the same signer's token, under the same key, minted for
// another network. Committed keys (the rule a network without genesis issuers uses) are held on both
// validation paths below.
func TestATokenFromAnotherNetworkIsRefusedByEveryTokenRule(t *testing.T) {
	k := testRSAKey(t, 41)
	a := ports.NodeID{0x81}
	fetch := func(ports.NodeID) *rsa.PublicKey { return &k.PublicKey }
	yes := func(ports.NodeID) bool { return true }
	for name, cfg := range map[string]Config{
		"fetched keys, no strict payloads": {},
		// Strict, keys pinned but no issuers named: the fetched-key strict rule (VerifyStrict).
		"fetched keys, strict payloads": {StrictPayloads: true,
			TokenIssuerKeys: map[ports.NodeID][]byte{a: blindtoken.MarshalPub(&k.PublicKey)}},
		"keys pinned in a closed genesis": {StrictPayloads: true, TokenIssuers: []ports.NodeID{a},
			TokenIssuerKeys: map[ports.NodeID][]byte{a: blindtoken.MarshalPub(&k.PublicKey)}},
	} {
		if err := cfg.verifyToken(testNet, oneSigToken(t, testNet, a, k), 1, fetch, yes, 0, nil); err != nil {
			t.Fatalf("%s: CONTROL: a token minted for this network must pass: %v", name, err)
		}
		if err := cfg.verifyToken(testNet, oneSigToken(t, otherNet, a, k), 1, fetch, yes, 0, nil); err == nil {
			t.Fatalf("%s: a token minted for another network under the same key must be refused", name)
		}
	}
}

// TestATokenFromAnotherNetworkIsRefusedOnBothPaths: on a network that commits publish keys, a
// signer that registered key K has its token for this network accepted by the node and committed
// under a floor box (control), and its token under the same K minted for another network refused
// by the node and by the box's composition alike.
func TestATokenFromAnotherNetworkIsRefusedOnBothPaths(t *testing.T) {
	f := pkNet(t)
	signer := f.keys[0]
	k := testRSAKey(t, 42)
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) { b.PublishKeys = []PublishKeyReg{pkReg(t, f, signer, k)} }))
	foreign := oneSigToken(t, otherNet, idOf(signer), k)
	pkBothRefuse(t, f, "a token minted for another network", pkBlock(t, f, func(b *Block) {
		b.Entries = []ports.Entry{pkTokenEntry(180, &foreign)}
	}), nil)
	commitAndBox(t, f, pkBlock(t, f, func(b *Block) {
		b.Entries = []ports.Entry{pkTokenEntry(181, pkToken(t, f.c.ChainID(), idOf(signer), k))}
	}))
}
