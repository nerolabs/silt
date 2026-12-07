package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// TestAPublishToANetworkNamingTooFewIssuersSaysSoBeforeSending: a network that needs 2 issuer
// signatures and names 1 issuer (a fresh network before its second anchor bonds) cannot take the
// publish. The client says why, in plain words, without starting a single stage of the gather; the
// error still matches node.ErrTokenAcquire. CONTROL: with enough issuers named the gather runs its
// stages and fails only for the reason it meets (the issuer is unreachable).
func TestAPublishToANetworkNamingTooFewIssuersSaysSoBeforeSending(t *testing.T) {
	nd, loop := testClientNode(t, 9631)
	one := []ports.NodeID{identity.FromSeed(9632).NodeID()}
	gather := func(k int) ([]string, error) {
		var marks []string
		var got error
		done := make(chan struct{})
		loop.Post("test", func() {
			acquirePublishToken(nd, one, k, func(leg string) { marks = append(marks, leg) },
				func(_ *ports.PublishToken, err error) { got = err; close(done) })
		})
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("acquirePublishToken never called back")
		}
		return marks, got
	}

	marks, err := gather(2)
	if err == nil || !errors.Is(err, node.ErrTokenAcquire) {
		t.Fatalf("2 signatures from 1 issuer must fail as ErrTokenAcquire: %v", err)
	}
	if want := "this network needs 2 issuer signatures; only 1 validators can issue so far"; !strings.Contains(err.Error(), want) {
		t.Fatalf("the refusal must say %q: %v", want, err)
	}
	if len(marks) != 0 {
		t.Fatalf("nothing may be sent before the refusal, but the gather ran stages %v", marks)
	}

	marks, err = gather(1)
	if strings.Join(marks, ",") != "keys,credits,sign" {
		t.Fatalf("CONTROL FAILED: with enough issuers named the gather must run its stages, ran %v", marks)
	}
	if err != nil && strings.Contains(err.Error(), "can issue so far") {
		t.Fatalf("CONTROL FAILED: a gather with enough issuers named must not report too few: %v", err)
	}
}
