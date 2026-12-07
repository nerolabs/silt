package httpregistry

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// TestAnEndorsedEntryCrossesTheRegistryWhole: a publish over HTTPS carries the entry's endorsements
// byte for byte, so the entry the registry submits is the one the issuers signed. Control: an entry
// without endorsements crosses as before.
func TestAnEndorsedEntryCrossesTheRegistryWhole(t *testing.T) {
	var seed [hybridsig.SeedSize]byte
	seed[0] = 7
	issuer := hybridsig.NewKeyFromSeed(seed[:])
	e := ports.Entry{Root: ports.HashBytes([]byte("r")), ManifestChunks: []ports.ChunkID{ports.HashBytes([]byte("m"))}, FileSize: 4096,
		Token: &ports.PublishToken{Serial: make([]byte, 32), Sigs: []ports.TokenSig{{Validator: ports.HashBytes([]byte("v")), Sig: []byte{1, 2}}}}}
	chainID := ports.HashBytes([]byte("net"))
	e.Endorsements = []ports.Endorsement{chain.Endorse(issuer, chainID, e)}
	for name, in := range map[string]ports.Entry{"endorsed": e, "control, no endorsements": func() ports.Entry { x := e; x.Endorsements = nil; return x }()} {
		raw, err := json.Marshal(toJSON(in))
		if err != nil {
			t.Fatal(err)
		}
		var ej entryJSON
		if err := json.Unmarshal(raw, &ej); err != nil {
			t.Fatal(err)
		}
		out, err := fromJSON(ej)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(in, out) || chain.EntryHash(in) != chain.EntryHash(out) {
			t.Fatalf("%s: the entry must cross the registry unchanged:\n in %+v\nout %+v", name, in, out)
		}
	}
	if !chain.VerifyEndorsement(chainID, e, e.Endorsements[0]) {
		t.Fatal("rig: the endorsement must verify")
	}
}
