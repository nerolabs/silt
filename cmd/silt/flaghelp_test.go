package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// Every rule a network's genesis commits says so in `silt daemon -h`: a founder is told to look for
// the mark. And no description holds a backquote pair, which the flag package takes for the value's
// name and prints in its place.
func TestDaemonHelpMarksEveryNetworkRule(t *testing.T) {
	if os.Getenv("SILT_PRINT_DAEMON_HELP") == "1" {
		_ = cmdDaemon([]string{"-h"}) // prints the help and exits
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDaemonHelpMarksEveryNetworkRule$")
	cmd.Env = append(os.Environ(), "SILT_PRINT_DAEMON_HELP=1")
	out, _ := cmd.CombinedOutput()
	help := map[string]string{}
	for _, part := range regexp.MustCompile(`(?m)^  -`).Split(string(out), -1)[1:] {
		name := strings.Fields(part)[0]
		help[name] = part
	}
	if len(help) < 50 {
		t.Fatalf("read only %d options from the help", len(help))
	}
	for _, gf := range genesisFlags {
		if !strings.Contains(help[gf.flag], "GENESIS CONFIG") {
			t.Errorf("-%s is a network rule, and its help does not say GENESIS CONFIG", gf.flag)
		}
	}
	for name, h := range help {
		first, _, _ := strings.Cut(h, "\n")
		if f := strings.Fields(first); len(f) > 2 {
			t.Errorf("-%s: the value's name is %q: a backquote pair in its description", name, strings.Join(f[1:], " "))
		}
	}
}

// A registry on another computer needs a pinned key; plain HTTP is for this computer only.
func TestPlainHTTPRegistryIsLocalOnly(t *testing.T) {
	for ref, ok := range map[string]bool{
		"http://127.0.0.1:1": true, "http://localhost:1": true, "http://[::1]:1": true,
		"http://192.0.2.7:1": false, "http://registry.example:1": false,
	} {
		if _, err := openRegistryClient(ref); (err == nil) != ok {
			t.Errorf("%s: %v; want accepted=%v", ref, err, ok)
		}
	}
}
