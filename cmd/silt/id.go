package main

import (
	"crypto/rand"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nerolabs/silt/adapters/diskissuer"
	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/blindtoken"
)

// cmdID prints the NodeID a daemon would use, WITHOUT launching one — so you can
// fill in `-attesters <ID>` (or `-bootstrap <ID>@ADDR`) before ever starting the
// peer it names. Role-4 validator setup was otherwise chicken-and-egg: to start
// A you needed B's ID, and to start B you bootstrapped to A (acceptance new-F1).
//
// It resolves the identity exactly as `silt daemon` does, so the printed ID is
// the one the daemon will actually use:
// - `-id-seed N` derives a deterministic identity (nothing is written);
// - otherwise the persistent keyfile under `-store` is loaded, minting one on
// First use just as the daemon would (so `silt id` then `silt daemon` on the
// same store share an identity).
//
// With `-listen ADDR` it also prints the `peer: ID@ADDR` bootstrap line.
func cmdID(args []string) error {
	fs := flag.NewFlagSet("id", flag.ExitOnError)
	idSeed := fs.Int64("id-seed", 0, "derive the identity from a seed (default: the -store keyfile) — matches 'silt daemon -id-seed'")
	storeDir := fs.String("store", ".silt-daemon", "store directory holding identity.pem (matches 'silt daemon -store')")
	listen := fs.String("listen", "", "if set, also print the peer: ID@ADDR bootstrap line for this address")
	publishKey := fs.Bool("publish-key", false, "also print this node's publish (token-issuing) key as ID:HEX, the form -token-issuer-keys takes, minted under -store on first use as the daemon would, and its token-issuer ID, the form -token-issuers takes: the hash of its hybrid identity key, which signs its publish endorsements")
	fs.Parse(args)
	if err := noStrayArgs(fs); err != nil {
		return err
	}

	var ident *identity.Identity
	if *idSeed != 0 {
		ident = identity.FromSeed(*idSeed)
	} else {
		// Mirror the daemon: the persistent identity lives in <store>/identity.pem,
		// minted on first use. Create the store dir so the mint can persist (the
		// daemon gets this for free via its chunk store).
		if err := os.MkdirAll(*storeDir, 0o755); err != nil {
			return fmt.Errorf("id: %w", err)
		}
		var err error
		ident, err = identity.LoadOrCreate(filepath.Join(*storeDir, "identity.pem"))
		if err != nil {
			return fmt.Errorf("id: %w", err)
		}
	}
	fmt.Println(ident.NodeID())
	if *listen != "" {
		fmt.Printf("peer: %s@%s\n", ident.NodeID(), *listen)
	}
	if *publishKey {
		is, err := diskissuer.Open(filepath.Join(*storeDir, "issuer"))
		if err != nil {
			return fmt.Errorf("id: %w", err)
		}
		key, err := is.LoadOrCreate(rand.Reader)
		if err != nil {
			return fmt.Errorf("id: %w", err)
		}
		fmt.Printf("publish-key: %s:%x\n", ident.NodeID(), blindtoken.MarshalPub(&key.PublicKey))
		// The issuer's ID for -token-issuers. It is the hash of this identity's hybrid key, so the
		// genesis that names it pins the key its publish endorsements are signed with.
		fmt.Printf("token-issuer: %s\n", ident.NodeID())
	}
	return nil
}
