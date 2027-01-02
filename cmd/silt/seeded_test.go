package main

import "testing"

func TestSeededIdentityStaysOnThisComputer(t *testing.T) {
	for _, c := range []struct {
		name     string
		seed     int64
		insecure bool
		addrs    map[string]string
		refused  bool
	}{
		{"no seed, public", 0, false, map[string]string{"-listen": "0.0.0.0:4001"}, false},
		{"seed on loopback", 7, false, map[string]string{"-listen": "127.0.0.1:0", "-serve-registry": "localhost:0"}, false},
		{"seed on IPv6 loopback", 7, false, map[string]string{"-listen": "[::1]:0"}, false},
		{"seed on every interface", 7, false, map[string]string{"-listen": "0.0.0.0:4001"}, true},
		{"seed on an empty host", 7, false, map[string]string{"-listen": ":4001"}, true},
		{"seed advertised", 7, false, map[string]string{"-listen": "127.0.0.1:0", "-advertise": "203.0.113.5:4001"}, true},
		{"seed on a public registry", 7, false, map[string]string{"-listen": "127.0.0.1:0", "-serve-registry": "0.0.0.0:4003"}, true},
		{"seed on a public relay", 7, false, map[string]string{"-listen": "127.0.0.1:0", "-relay": "0.0.0.0:4002"}, true},
		{"seed, said on purpose", 7, true, map[string]string{"-listen": "0.0.0.0:4001"}, false},
	} {
		if err := refuseSeededIdentity(c.seed, c.insecure, c.addrs); (err != nil) != c.refused {
			t.Errorf("%s: got %v, want refused=%v", c.name, err, c.refused)
		}
	}
}
