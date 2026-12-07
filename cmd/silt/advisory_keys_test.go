package main

import (
	"encoding/hex"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
)

// TestAdvisoryKeygenEmitsAHybridKeyMaintainersAccepts: maintainer keys are hybrid. `silt advisory
// keygen` prints the whole 1,344-byte public key, -maintainers accepts exactly what it prints, and
// the key file signs as that key. An Ed25519-width key, the old format, and a truncated hybrid key
// are refused; the accepted set is the positive control.
func TestAdvisoryKeygenEmitsAHybridKeyMaintainersAccepts(t *testing.T) {
	dir := t.TempDir()
	re := regexp.MustCompile(`maintainer public key: ([0-9a-f]+)`)
	var pubs []string
	for i := 0; i < 3; i++ {
		path := filepath.Join(dir, "m"+string(rune('0'+i))+".key")
		var kerr error
		out := captureStdout(t, func() { kerr = advisoryKeygen([]string{"-out", path}) })
		if kerr != nil {
			t.Fatalf("keygen: %v", kerr)
		}
		m := re.FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("keygen printed no public key:\n%s", out)
		}
		if len(m[1]) != 2*hybridsig.PublicKeySize {
			t.Fatalf("keygen printed a %d-hex-digit key, want %d (a hybrid public key)", len(m[1]), 2*hybridsig.PublicKeySize)
		}
		priv, err := readMaintainerKey(path)
		if err != nil {
			t.Fatalf("the key file keygen wrote does not read back: %v", err)
		}
		if hex.EncodeToString(priv.Public()) != m[1] {
			t.Fatal("the printed public key is not the key file's")
		}
		pubs = append(pubs, m[1])
	}
	keys, err := parseMaintainers(strings.Join(pubs, ","), 2)
	if err != nil || len(keys) != 3 {
		t.Fatalf("-maintainers must accept the keys keygen prints: %d keys, %v", len(keys), err)
	}
	for _, bad := range []string{
		strings.Repeat("ab", 32), // an Ed25519-width key
		pubs[0][:64],             // a hybrid key cut to the old width
		pubs[0][:len(pubs[0])-2], // one byte short
	} {
		if _, err := parseMaintainers(bad+","+pubs[1], 2); err == nil {
			t.Fatalf("-maintainers accepted a %d-hex-digit key", len(bad))
		}
	}
}
