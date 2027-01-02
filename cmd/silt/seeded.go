package main

import (
	"fmt"
	"net"
)

// refuseSeededIdentity stops a node from facing other computers under an -id-seed identity. The seed
// is a small number that anyone can try, and the seed is the private key: whoever guesses it can
// sign as this node. On loopback that is a convenience for demos; on a reachable address it is a
// stolen identity waiting to happen, so it takes -id-seed-insecure to say so on purpose.
func refuseSeededIdentity(seed int64, insecure bool, addrs map[string]string) error {
	if seed == 0 || insecure {
		return nil
	}
	for _, flag := range []string{"-listen", "-advertise", "-serve-registry", "-relay"} {
		if addr := addrs[flag]; addr != "" && !loopbackAddr(addr) {
			return fmt.Errorf("-id-seed with %s %s: anyone who guesses the seed has this node's private key, so a seeded identity is for this computer only; drop -id-seed to use a key file, or add -id-seed-insecure on a throwaway test network", flag, addr)
		}
	}
	return nil
}

// loopbackAddr reports whether HOST:PORT names this computer only. An empty host is every interface.
func loopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
