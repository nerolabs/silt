package identity

import (
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nerolabs/silt/core/hybridsig"
)

// tlsPair completes a TLS 1.3 handshake between a and b and returns both
// ends over loopback TCP: client (a) and server (b), each presenting its identity certificate.
func tlsPair(t *testing.T, a, b *Identity) (*tls.Conn, *tls.Conn) {
	t.Helper()
	ca, err := a.Certificate()
	if err != nil {
		t.Fatal(err)
	}
	cb, err := b.Certificate()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() { c, _ := ln.Accept(); accepted <- c }()
	x, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	y := <-accepted
	cli := tls.Client(x, ClientConfig(ca, b.NodeID()))
	srv := tls.Server(y, &tls.Config{Certificates: []tls.Certificate{cb}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13})
	errc := make(chan error, 1)
	go func() { errc <- srv.Handshake() }()
	if err := cli.Handshake(); err != nil {
		t.Fatalf("client handshake: %v", err)
	}
	if err := <-errc; err != nil {
		t.Fatalf("server handshake: %v", err)
	}
	return cli, srv
}

func TestBothSidesProveTheirIdentityOverTheSession(t *testing.T) {
	a, b := FromSeed(11), FromSeed(12)
	cli, srv := tlsPair(t, a, b)
	defer cli.Close()
	defer srv.Close()
	got := make(chan error, 1)
	go func() {
		id, err := ExchangeSessionProof(srv, b, 5*time.Second)
		if err == nil && id != a.NodeID() {
			err = io.ErrUnexpectedEOF
		}
		got <- err
	}()
	id, err := ExchangeSessionProof(cli, a, 5*time.Second)
	if err != nil || id != b.NodeID() {
		t.Fatalf("CONTROL: the client's view of the proof: id %v err %v, want %v", id, err, b.NodeID())
	}
	if err := <-got; err != nil {
		t.Fatalf("CONTROL: the server refused the client's proof: %v", err)
	}
}

// Each negative stands in for the server: it completes a real handshake with its own certificate,
// then writes a proof that differs from an honest one in exactly one way. The client must refuse it.
func TestASessionProofThatIsNotThisSessionsIsRefused(t *testing.T) {
	a, b := FromSeed(21), FromSeed(22)
	cases := map[string]func(srv *tls.Conn) []byte{
		// A proof B made for ANOTHER session: valid signature, wrong exporter value. This is what a
		// quantum attacker replaying B's earlier proof would send.
		"replayed from another session": func(*tls.Conn) []byte {
			other := make([]byte, 32)
			return append(b.Public(), b.key.Sign(sessionProofDomain, other)...)
		},
		// A proof by a different identity over the right exporter.
		"another identity's proof": func(srv *tls.Conn) []byte {
			c := FromSeed(23)
			ekm := exporter(srv)
			return append(c.Public(), c.key.Sign(sessionProofDomain, ekm)...)
		},
		// B's key, the right exporter, the wrong domain.
		"wrong domain": func(srv *tls.Conn) []byte {
			ekm := exporter(srv)
			return append(b.Public(), b.key.Sign("silt/other/v1", ekm)...)
		},
		// The Ed25519 half signed correctly, the ML-DSA half zeroed: an Ed25519-only proof.
		"Ed25519 half only": func(srv *tls.Conn) []byte {
			ekm := exporter(srv)
			sig := b.key.Sign(sessionProofDomain, ekm)
			copy(sig[:hybridsig.MLDSASigSize], make([]byte, hybridsig.MLDSASigSize))
			return append(b.Public(), sig...)
		},
	}
	for name, forge := range cases {
		t.Run(name, func(t *testing.T) {
			cli, srv := tlsPair(t, a, b)
			defer cli.Close()
			defer srv.Close()
			go func() {
				// Drain the client's honest proof, then answer with the forgery.
				io.ReadFull(srv, make([]byte, SessionProofSize))
				srv.Write(forge(srv))
			}()
			if id, err := ExchangeSessionProof(cli, a, 5*time.Second); err == nil {
				t.Fatalf("a forged proof (%s) was accepted as %v", name, id)
			}
		})
	}
}

func exporter(c *tls.Conn) []byte {
	st := c.ConnectionState()
	ekm, err := st.ExportKeyingMaterial(sessionProofLabel, nil, 32)
	if err != nil {
		panic(err)
	}
	return ekm
}
