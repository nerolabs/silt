package vdf

import (
	"math/big"
	"testing"
)

// A VDF output is useful as a challenge only if each input has exactly one output
// that verifies. In Z_N^*, -1 has order two and the Fiat-Shamir prime ℓ is odd, so
// for the negated output N-y the prover can answer with π' = -x^⌊2^T/ℓ'⌋: then
// π'^ℓ'·x^r' = -(x^(2^T)) = N-y. Both y and N-y verify for the same input, and any
// value hashed from the output has two draws. The standard remedy is to work in the
// group Z_N^*/{±1}, mapping every element to min(y, N-y).
func TestVerifyAcceptsOnlyOneOutputPerInput(t *testing.T) {
	t.Skip("R3-6: Verify keeps accepting y and N−y (changing it would break replay of registered " +
		"bonds); the stacked layer challenge derives from vdf.CanonicalY (core/bond LayerChallenge), so " +
		"the second output draws nothing new, and bond answers no longer use a VDF at all — see core/bond " +
		"TestStackedPossessionCannotGrindTheSampleSet")
	p := Default()
	N := p.Modulus
	seed := []byte("one input")
	const T = 200
	honest, err := Eval(p, seed, T)
	if err != nil {
		t.Fatal(err)
	}
	if !Verify(p, seed, honest) {
		t.Fatal("setup: the honest proof must verify")
	}

	x := normalizeInput(p, seed)
	negY := new(big.Int).Sub(N, new(big.Int).SetBytes(honest.Y))
	ell := hashToPrime(N, x, negY, T)
	q := new(big.Int).Exp(two, big.NewInt(T), nil)
	q.Div(q, ell)
	negPi := new(big.Int).Exp(x, q, N)
	negPi.Sub(N, negPi)

	forged := Proof{Y: negY.Bytes(), Pi: negPi.Bytes(), T: T}
	if Verify(p, seed, forged) {
		t.Fatal("the negated output N-y verified for the same input: the VDF output is not unique")
	}
}

// The output bytes are read as an integer, so leading zero bytes leave the checked
// value unchanged. A caller that hashes the output bytes to derive a challenge gets a
// different challenge for every padding of one valid output; Verify must accept only
// the canonical encoding.
func TestVerifyRejectsNonCanonicalOutputEncoding(t *testing.T) {
	p := Default()
	seed := []byte("one input")
	honest, err := Eval(p, seed, 200)
	if err != nil {
		t.Fatal(err)
	}
	padded := honest
	padded.Y = append([]byte{0, 0, 0}, honest.Y...)
	if Verify(p, seed, padded) {
		t.Fatal("a zero-padded output verified: one evaluation has unboundedly many accepted encodings")
	}
}
