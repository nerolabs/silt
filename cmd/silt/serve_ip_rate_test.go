package main

import "testing"

// TestServeAddressRateDefaults: -serve-ip-rate defaults to twice -serve-rate, is off with no
// -serve-rate, takes an explicit size, and 0 turns it off.
func TestServeAddressRateDefaults(t *testing.T) {
	for _, c := range []struct {
		ip, peer string
		want     int64
	}{
		{"", "", 0},
		{"", "2M", 4 << 20},
		{"8M", "2M", 8 << 20},
		{"8M", "", 8 << 20},
		{"0", "2M", 0},
	} {
		got, err := serveAddressRate(c.ip, c.peer)
		if err != nil || got != c.want {
			t.Errorf("serveAddressRate(%q, %q) = %d, %v; want %d", c.ip, c.peer, got, err, c.want)
		}
	}
	if _, err := serveAddressRate("fast", ""); err == nil {
		t.Error("a malformed -serve-ip-rate was accepted")
	}
}
