package tcpnet

import (
	"crypto/tls"
	"net"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// TRAFFIC RECORDED TODAY CANNOT BE DECRYPTED BY A QUANTUM COMPUTER LATER. Peer connections are TLS
// 1.3, and Go's default key exchange is the hybrid X25519 + ML-KEM-768 (NIST FIPS 203): it stays
// secret if either half holds. Nothing in silt asks for it; it holds only because no tls.Config in
// the transport sets CurvePreferences and no build sets GODEBUG=tlsmlkem=0. This test is what notices
// if either ever happens, or if a Go upgrade changes the default.
//
// It drives the REAL listener (New) and the REAL dial path (dialPeerLane) on both lanes, and reads
// the group the handshake actually negotiated.
func TestPeerConnectionsNegotiateThePostQuantumHybridKeyExchange(t *testing.T) {
	srv, loopS := newTransport(t, 910)
	defer func() { srv.Close(); loopS.Stop() }()
	cli, loopC := newTransport(t, 911)
	defer func() { cli.Close(); loopC.Stop() }()
	to := identity.FromSeed(910).NodeID()

	for _, ctrl := range []bool{false, true} {
		conn, err := cli.dialPeerLane(to, srv.Addr(), ctrl)
		if err != nil {
			t.Fatalf("dial (control lane %v): %v", ctrl, err)
		}
		got := conn.ConnectionState().CurveID
		conn.Close()
		if got != tls.X25519MLKEM768 {
			t.Fatalf("peer connection (control lane %v) negotiated key exchange %v, want %v. "+
				"Recorded traffic would be open to a future quantum computer. Look for CurvePreferences "+
				"in a tls.Config, GODEBUG=tlsmlkem=0, or a changed Go default.", ctrl, got, tls.X25519MLKEM768)
		}
	}

	// CONTROL: the same listener, dialled by a client that offers only classical X25519, negotiates
	// X25519. Otherwise the field read above could be a constant rather than the handshake's result.
	cfg := identity.ClientConfig(cli.cert, to)
	cfg.NextProtos = lanesFor(false)
	cfg.CurvePreferences = []tls.CurveID{tls.X25519}
	raw, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", srv.Addr(), cfg)
	if err != nil {
		t.Fatalf("control dial: %v", err)
	}
	got := raw.ConnectionState().CurveID
	raw.Close()
	if got != tls.X25519 {
		t.Fatalf("control: a classical-only client negotiated %v, want %v", got, tls.X25519)
	}
}
