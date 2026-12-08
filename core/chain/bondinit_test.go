package chain

import (
	"bytes"
	"errors"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// bondInitTestEnv: every height has a nonce; a layer proof verifies iff it is "good".
func bondInitTestEnv() bondInitEnv {
	return bondInitEnv{
		chainID:      ports.Hash{1},
		minBond:      1 << 20,
		minBondBytes: 1 << 20,
		verifyLayer: func(_ []byte, _ int64, layers int, _ uint64, _ int, _, _, _ ports.Hash, k int, proof []byte) bool {
			return layers == StackLayers && k == StackInitK && bytes.Equal(proof, []byte("good"))
		},
		// Every challenge draw has closed, so a step's only gate is its own ordering.
		draw: func(ms uint64) (BeaconDraw, bool) { return BeaconDraw{R: ports.Hash{byte(ms)}, Close: 1}, true },
	}
}

// runInit drives a full initialization from height h0, proving each layer at the earliest valid
// height, and returns the record and the height after.
func runInit(t *testing.T, env bondInitEnv, key *hybridsig.PrivateKey, rec BondInitRec, exists bool, size int64, h0 uint64, rootSeed byte) (BondInitRec, uint64) {
	t.Helper()
	h := h0
	for j := uint32(0); j < StackLayers; j++ {
		var err error
		rec, err = bondInitNext(env, rec, exists, NewBondInitCommit(key, env.chainID, size, j, ports.Hash{rootSeed, byte(j)}), h, ports.Hash{0x9})
		if err != nil {
			t.Fatalf("commit layer %d at %d: %v", j, h, err)
		}
		exists = true
		h++ // the proof may ride the very next block once its draw has closed
		if rec, err = bondInitNext(env, rec, true, NewBondInitProve(key, env.chainID, size, j, []byte("good")), h, ports.Hash{0x9}); err != nil {
			t.Fatalf("prove layer %d at %d: %v", j, h, err)
		}
		h++
	}
	return rec, h
}

func TestBondInitHappyPathBindsTheFinalRoot(t *testing.T) {
	env := bondInitTestEnv()
	key := hybridsig.NewKeyFromSeed(bytes.Repeat([]byte{3}, 32))
	rec, _ := runInit(t, env, key, BondInitRec{}, false, 2<<20, 100, 0xAA)
	if !rec.Done() || rec.Final != (ports.Hash{0xAA, StackLayers - 1}) || rec.FinalSize != 2<<20 {
		t.Fatalf("after a full initialization: %+v", rec)
	}
}

// ADVERSARY-HOLDS: ChosenInitChallenge -- the prover submits a layer proof in its own commit block
// (before the committed seed exists), out of order, at another size, signed by another key, or
// one the verifier rejects (a proof for a challenge of its own choosing: see
// TestStackedInitializationEndToEnd for the real beacon-derived challenge).
// CAPABILITY-CONTROL: ChosenInitChallenge -- TestBondInitHappyPathBindsTheFinalRoot: the same
// proofs in the next block are accepted.
func TestBondInitRefusesOutOfOrderAndEarlyAndForged(t *testing.T) {
	env := bondInitTestEnv()
	key := hybridsig.NewKeyFromSeed(bytes.Repeat([]byte{3}, 32))
	other := hybridsig.NewKeyFromSeed(bytes.Repeat([]byte{4}, 32))
	const size = 2 << 20
	rec, err := bondInitNext(env, BondInitRec{}, false, NewBondInitCommit(key, env.chainID, size, 0, ports.Hash{9}), 100, ports.Hash{0x9})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		e BondInit
		h uint64
	}{
		"prove in its own commit block":   {NewBondInitProve(key, env.chainID, size, 0, []byte("good")), 100},
		"a bad proof":                     {NewBondInitProve(key, env.chainID, size, 0, []byte("bad")), 106},
		"commit layer 1 before proving 0": {NewBondInitCommit(key, env.chainID, size, 1, ports.Hash{8}), 106},
		"restart while initializing":      {NewBondInitCommit(key, env.chainID, size, 0, ports.Hash{7}), 106},
		"prove at another size":           {NewBondInitProve(key, env.chainID, size*2, 0, []byte("good")), 106},
		"a layer beyond L":                {NewBondInitCommit(key, env.chainID, size, StackLayers, ports.Hash{6}), 106},
	}
	for name, c := range cases {
		if _, err := bondInitNext(env, rec, true, c.e, c.h, ports.Hash{0x9}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	forged := NewBondInitProve(other, env.chainID, size, 0, []byte("good"))
	forged.Validator = key.Public()
	if _, err := bondInitNext(env, rec, true, forged, 106, ports.Hash{0x9}); err == nil {
		t.Error("a proof signed by another key was accepted")
	}
	if _, err := bondInitNext(env, BondInitRec{}, false, NewBondInitCommit(key, env.chainID, 1<<10, 0, ports.Hash{9}), 100, ports.Hash{0x9}); err == nil {
		t.Error("a commit below the bond floor was accepted")
	}
	if _, err := bondInitNext(env, rec, true, NewBondInitProve(key, env.chainID, size, 0, []byte("good")), 100, ports.Hash{0x9}); !errors.Is(err, ErrBondInitTooSoon) {
		t.Errorf("a proof in its own commit block: %v, want too soon", err)
	}
}

// TestBondInitExpiryAndCooldownBoundTheTries: a missed Prove expires the initialization, and a
// new one cannot start until the cooldown ends. That is what bounds the challenges a cheater can
// draw (the council's k ≥ ln(A/δ)/ε).
func TestBondInitExpiryAndCooldownBoundTheTries(t *testing.T) {
	env := bondInitTestEnv()
	key := hybridsig.NewKeyFromSeed(bytes.Repeat([]byte{3}, 32))
	const size = 2 << 20
	rec, _ := bondInitNext(env, BondInitRec{}, false, NewBondInitCommit(key, env.chainID, size, 0, ports.Hash{9}), 100, ports.Hash{0x9})
	dl := rec.deadline()
	if _, err := bondInitNext(env, rec, true, NewBondInitProve(key, env.chainID, size, 0, []byte("good")), dl+1, ports.Hash{0x9}); err == nil {
		t.Fatal("a proof after the deadline was accepted")
	}
	if _, err := bondInitNext(env, rec, true, NewBondInitCommit(key, env.chainID, size, 0, ports.Hash{5}), dl+1, ports.Hash{0x9}); err == nil {
		t.Fatal("a fresh start inside the cooldown was accepted")
	}
	if _, err := bondInitNext(env, rec, true, NewBondInitCommit(key, env.chainID, size, 0, ports.Hash{5}), dl+stackCooldown, ports.Hash{0x9}); err != nil {
		t.Fatalf("a fresh start after the cooldown was refused: %v", err)
	}
}

// TestBondInitReplotKeepsTheBoundRoot: starting a new initialization (re-plot or resize) keeps
// the previous final root bound until the new one completes, so the identity keeps renewing.
func TestBondInitReplotKeepsTheBoundRoot(t *testing.T) {
	env := bondInitTestEnv()
	key := hybridsig.NewKeyFromSeed(bytes.Repeat([]byte{3}, 32))
	rec, h := runInit(t, env, key, BondInitRec{}, false, 2<<20, 100, 0xAA)
	first := rec.Final
	mid, err := bondInitNext(env, rec, true, NewBondInitCommit(key, env.chainID, 4<<20, 0, ports.Hash{0xBB}), h, ports.Hash{0x9})
	if err != nil {
		t.Fatal(err)
	}
	if mid.Final != first || mid.FinalSize != 2<<20 {
		t.Fatalf("a re-plot in progress dropped the bound root: %+v", mid)
	}
	done, _ := runInit(t, env, key, rec, true, 4<<20, h, 0xBB)
	if done.Final == first || done.FinalSize != 4<<20 {
		t.Fatalf("a completed re-plot did not rebind: %+v", done)
	}
}
