package relay

import (
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// The relay's own connections (a registration, a connect, an accept) prove each side's hybrid
// identity over the session before any frame, as tcpnet's peer connections do
// (identity.ExchangeSessionProof). The certificate's binding alone is static: whoever has seen a
// node's certificate can present it again, and only the handshake's Ed25519 signature shows the key.

// TestARelayRefusesAControlFrameWithoutASessionProof: a dialer that completes the TLS handshake with a
// real identity's certificate but sends a register frame instead of a session proof is dropped, and
// registers nothing. Positive control: an honest client registers.
func TestARelayRefusesAControlFrameWithoutASessionProof(t *testing.T) {
	identR, identB := identity.FromSeed(31), identity.FromSeed(32)
	srv, err := Serve("127.0.0.1:0", identR, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	cert, _ := identB.Certificate()
	conn, err := tls.Dial("tcp", srv.Addr(), identity.ClientConfig(cert, identR.NodeID()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := writeCtrl(conn, ctrl{Op: "register"}); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	io.ReadAll(conn) // the relay drops the conn; give it the moment to decide
	if n := srv.Registered(); n != 0 {
		t.Fatalf("a dialer that proved nothing over the session registered (%d registrations)", n)
	}

	cl, err := NewClient(identB, identR.NodeID(), srv.Addr(), func(c net.Conn) { c.Close() }, nil)
	if err != nil {
		t.Fatal(err)
	}
	startClient(t, cl)
	if n := srv.Registered(); n != 1 {
		t.Fatalf("CONTROL: an honest client must register, got %d", n)
	}
}

// TestARelayClientRefusesARelayThatProvesNothing: a listener holding the relay's certificate that
// completes the handshake but answers with a frame instead of its own proof is not the relay: the dial fails. Positive control: the real relay is reached.
func TestARelayClientRefusesARelayThatProvesNothing(t *testing.T) {
	identR, identS, identB := identity.FromSeed(41), identity.FromSeed(42), identity.FromSeed(43)
	cert, _ := identR.Certificate()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert},
		ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		tc := c.(*tls.Conn)
		if tc.Handshake() != nil {
			return
		}
		// It answers as a relay would, without proving anything over the session, then
		// drains what the client sends and hangs up.
		writeCtrl(tc, ctrl{Op: "ok"})
		tc.SetReadDeadline(time.Now().Add(2 * time.Second))
		io.Copy(io.Discard, tc)
	}()
	if conn, err := DialThrough(identS, identR.NodeID(), ln.Addr().String(), identB.NodeID()); err == nil {
		conn.Close()
		t.Fatal("a relay that proved nothing over the session was trusted")
	}

	srv, err := Serve("127.0.0.1:0", identR, Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if _, err := dialRelay(identS, identR.NodeID(), srv.Addr()); err != nil {
		t.Fatalf("CONTROL: the real relay must be reached: %v", err)
	}
}
