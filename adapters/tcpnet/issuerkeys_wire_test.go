package tcpnet

import (
	"bytes"
	"testing"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/ports"
)

// TestCommittedIssuerKeysCrossTheWire: the committed publish keys beside a canonical issuer list
// survive the frame encoding; absent stays absent and empty stays empty but present (the two mean
// different things: "this network commits no keys" against "it commits them, none here"); an
// over-bound list arrives empty, never absent, so a receiver refuses it rather than downgrade.
func TestCommittedIssuerKeysCrossTheWire(t *testing.T) {
	round := func(m ports.Message) ports.Message {
		t.Helper()
		raw, err := encMode.Marshal(toWire(m))
		if err != nil {
			t.Fatal(err)
		}
		var w wireMsg
		if err := cbor.Unmarshal(raw, &w); err != nil {
			t.Fatal(err)
		}
		return fromWire(w)
	}
	keys := [][]byte{{0x30, 0x01}, nil, {0x30, 0x02}}
	got := round(ports.Message{Kind: ports.MsgCanonicalIssuersReply, IssuerKeys: keys})
	if len(got.IssuerKeys) != 3 || !bytes.Equal(got.IssuerKeys[0], keys[0]) || len(got.IssuerKeys[1]) != 0 || !bytes.Equal(got.IssuerKeys[2], keys[2]) {
		t.Fatalf("keys did not round-trip: %x", got.IssuerKeys)
	}
	if got := round(ports.Message{Kind: ports.MsgCanonicalIssuersReply}); got.IssuerKeys != nil {
		t.Fatal("absent keys must stay absent")
	}
	if got := round(ports.Message{Kind: ports.MsgCanonicalIssuersReply, IssuerKeys: [][]byte{}}); got.IssuerKeys == nil {
		t.Fatal("an empty key list must stay present")
	}
	over := make([][]byte, maxIssuerKeysOnWire+1)
	if got := round(ports.Message{Kind: ports.MsgCanonicalIssuersReply, IssuerKeys: over}); got.IssuerKeys == nil || len(got.IssuerKeys) != 0 {
		t.Fatalf("an over-bound list must arrive empty, not absent (got %d, nil %v)", len(got.IssuerKeys), got.IssuerKeys == nil)
	}
}
