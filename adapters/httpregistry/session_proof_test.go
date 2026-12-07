package httpregistry

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/registry"
	"github.com/nerolabs/silt/ports"
)

// A pinned client trusts a registry only after it proves its hybrid identity over the session
// (identity.SessionProof, the exporter binding tcpnet and the relay use). The certificate's binding
// alone is static: whoever has seen the registry's certificate can present it again, and only the
// handshake's Ed25519 signature shows the key.

// fakeRegistry serves HTTPS with ident's certificate and answers every request with proof (nil: 404
// everywhere), standing in for a host that presents the registry's certificate without its key.
func fakeRegistry(t *testing.T, ident *identity.Identity, proof func() []byte) string {
	t.Helper()
	cert, _ := ident.Certificate()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == sessionProofPath && proof != nil {
			w.Write(proof())
			return
		}
		http.NotFound(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "https://" + ln.Addr().String()
}

// rawProof fetches a registry's session proof over a session of its own, as an attacker relaying
// it would.
func rawProof(t *testing.T, base string, expect ports.NodeID) []byte {
	t.Helper()
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, VerifyPeerCertificate: identity.VerifyExpected(expect), MinVersion: tls.VersionTLS13}}}
	resp, err := hc.Get(base + sessionProofPath)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || len(b) != identity.SessionProofSize {
		t.Fatalf("rig: the real registry must serve a session proof (%s, %d bytes)", resp.Status, len(b))
	}
	return b
}

// TestAPinnedClientRefusesARegistryThatProvesNothing: a host with the registry's certificate that
// serves no session proof is not the registry, and neither is one that relays a proof made over a
// different session. Positive control: the real registry answers.
func TestAPinnedClientRefusesARegistryThatProvesNothing(t *testing.T) {
	ident := identity.FromSeed(7301)
	addr, stop, err := ServeTLS("127.0.0.1:0", ident, registry.New())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	real := "https://" + addr
	ctx := context.Background()
	root := ports.HashBytes([]byte("nothing published"))

	silent := fakeRegistry(t, ident, nil)
	if _, _, err := NewPinnedClient(silent, ident.NodeID()).Lookup(ctx, root); err == nil {
		t.Fatal("a registry that proved nothing over the session was trusted")
	}
	relayed := fakeRegistry(t, ident, func() []byte { return rawProof(t, real, ident.NodeID()) })
	if _, _, err := NewPinnedClient(relayed, ident.NodeID()).Lookup(ctx, root); err == nil {
		t.Fatal("a session proof relayed from another session was trusted")
	}

	if _, found, err := NewPinnedClient(real, ident.NodeID()).Lookup(ctx, root); err != nil || found {
		t.Fatalf("CONTROL: the real registry must answer: found=%v %v", found, err)
	}
}

// TestASessionProofIsServedOnlyOverTLS: the plain-HTTP server has no session to bind, so it serves
// no proof. Positive control: the TLS server does (rawProof's own check).
func TestASessionProofIsServedOnlyOverTLS(t *testing.T) {
	addr, stop, err := Serve("127.0.0.1:0", registry.New())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	resp, err := http.Get("http://" + addr + sessionProofPath)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("a plain-HTTP registry served a session proof")
	}
	ident := identity.FromSeed(7302)
	taddr, tstop, err := ServeTLS("127.0.0.1:0", ident, registry.New())
	if err != nil {
		t.Fatal(err)
	}
	defer tstop()
	rawProof(t, "https://"+taddr, ident.NodeID())
}
