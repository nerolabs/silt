package tcpnet

import (
	"crypto/tls"
	"net"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
)

// fixtureProve is what a hand-built fixture peer does where the transport would: finish the TLS
// handshake, then the post-handshake identity proof (identity.ExchangeSessionProof). A fixture that
// skipped it would never be adopted, because a real transport proves before its first frame. It
// reports whether both completed.
func fixtureProve(c net.Conn, ident *identity.Identity) bool {
	tc, ok := c.(*tls.Conn)
	if !ok || tc.Handshake() != nil {
		return false
	}
	_, err := identity.ExchangeSessionProof(tc, ident, 5*time.Second)
	return err == nil
}
