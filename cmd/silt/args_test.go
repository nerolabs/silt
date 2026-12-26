package main

import (
	"flag"
	"io"
	"os"
	"strings"
	"testing"
)

// TestASizeIsReadWhole: a size read only as far as it parses would turn "50GB" into 50 bytes, and
// one past the largest int64 into a negative pledge.
func TestASizeIsReadWhole(t *testing.T) {
	for in, want := range map[string]int64{"500M": 500 << 20, "2g": 2 << 30, "4096": 4096, " 1K ": 1 << 10} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "-1", "50GB", "50GiB", "1.5G", "2G junk", "99999999999999999999", "9999999999T", "G"} {
		if got, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) = %d, want a refusal", in, got)
		}
	}
}

// TestAStrayWordIsRefused: flag parsing stops at the first word that is not an option, so every
// option after it would be dropped without a message.
func TestAStrayWordIsRefused(t *testing.T) {
	parse := func(args ...string) error {
		fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.Bool("mdns", true, "")
		fs.String("writers", "", "")
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		return noStrayArgs(fs)
	}
	if err := parse("-mdns=false", "-writers", "10.0.0.0/8"); err != nil {
		t.Errorf("a clean command line was refused: %v", err)
	}
	for _, args := range [][]string{{"...", "-writers", "10.0.0.0/8"}, {"-mdns", "false", "-writers", "10.0.0.0/8"}} {
		if err := parse(args...); err == nil || !strings.Contains(err.Error(), "would be ignored") {
			t.Errorf("%q: got %v, want a refusal", args, err)
		}
	}
}

// TestAskingForHelpIsNotAnError: the commands with subcommands answer -h with their usage.
func TestAskingForHelpIsNotAnError(t *testing.T) {
	for name, cmd := range map[string]func([]string) error{"swarm": cmdSwarm, "sim": cmdSim, "net": cmdNet, "advisory": cmdAdvisory} {
		for _, h := range []string{"-h", "--help", "help"} {
			if err := cmd([]string{h}); err != nil {
				t.Errorf("silt %s %s: %v", name, h, err)
			}
		}
	}
}

// A bond that cannot be read stops the validator. It used to start with no bond at all.
func TestABondIsReadOrRefused(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, " 0 ": 0, "8M": 8 << 20} {
		if got, err := parseBond(in); err != nil || got != want {
			t.Errorf("parseBond(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"50GB", "", "-1", "0x10"} {
		if got, err := parseBond(in); err == nil {
			t.Errorf("parseBond(%q) = %d, want a refusal", in, got)
		}
	}
	t.Setenv("TMPDIR", os.TempDir()) // the daemon sets it when it is unset, for the whole process
	if err := cmdDaemon([]string{"-store", t.TempDir(), "-listen", "127.0.0.1:0", "-mdns=false", "-validator", "-min-rep", "0", "-quorum", "0", "-bond", "50GB"}); err == nil || !strings.Contains(err.Error(), "-bond") {
		t.Errorf("a daemon with -bond 50GB answered %v, want it refused", err)
	}
}

// An option after a stray word is refused before anything is signed.
func TestAdvisorySignRefusesAStrayWord(t *testing.T) {
	err := advisorySign([]string{"-key", "k", "-chain-id", "c", "-file", "f", "-floor", "5", "-tier", "notice", "stray", "-floor", "10"})
	if err == nil || !strings.Contains(err.Error(), "stray") {
		t.Fatalf("got %v, want the stray word refused", err)
	}
}
