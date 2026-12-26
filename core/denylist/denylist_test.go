package denylist_test

import (
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/denylist"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/ports"
)

func TestAddDeniedNilSafe(t *testing.T) {
	var nilSet *denylist.Set
	if nilSet.Denied(ports.HashBytes([]byte("x"))) {
		t.Fatal("nil set must deny nothing")
	}
	s := denylist.New()
	r := ports.HashBytes([]byte("bad"))
	if s.Denied(r) {
		t.Fatal("empty set denies nothing")
	}
	s.Add(r)
	if !s.Denied(r) || s.Len() != 1 {
		t.Fatal("Add/Denied broken")
	}
	if s.Denied(ports.HashBytes([]byte("good"))) {
		t.Fatal("only added roots are denied")
	}
}

func TestLoadInto(t *testing.T) {
	r1 := ports.HashBytes([]byte("one"))
	r2 := ports.HashBytes([]byte("two"))
	text := "# a comment\n" + r1.String() + "\n\n  " + r2.String() + "  \n"
	s := denylist.New()
	if err := denylist.LoadInto(s, strings.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	if s.Len() != 2 || !s.Denied(r1) || !s.Denied(r2) {
		t.Fatalf("loaded %d roots, want 2 (comments and blanks skipped)", s.Len())
	}
}

// TestABadLineIsRefusedByNumber: a takedown the operator typed wrongly must not be dropped in
// silence. A link gets the root hash to write in its place.
func TestABadLineIsRefusedByNumber(t *testing.T) {
	root := ports.HashBytes([]byte("one"))
	full := link.Handle{Root: root, Key: ports.HashBytes([]byte("key"))}.String()
	for _, c := range []struct{ line, want string }{
		{root.String()[:63], "line 2 is not a root hash"},
		{"not-hex-garbage", "line 2 is not a root hash"},
		{full, "line 2 is a silt link; write its root hash instead: " + root.String()},
	} {
		err := denylist.LoadInto(denylist.New(), strings.NewReader("# list\n"+c.line+"\n"))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: got %v, want an error with %q", c.line, err, c.want)
		}
	}
}
