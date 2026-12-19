package servestore

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nerolabs/silt/ports"
)

func TestDiskRoundTripAndCorruptRefusal(t *testing.T) {
	p := filepath.Join(t.TempDir(), "serve-day.json")
	d := New(p)
	if _, ok, err := d.Load(); ok || err != nil {
		t.Fatalf("empty store: ok=%v err=%v", ok, err)
	}
	want := ports.ServeDay{Day: 20806, Reserved: 3 << 30}
	if err := d.Save(want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := New(p).Load()
	if err != nil || !ok || got != want {
		t.Fatalf("reload: %+v ok=%v err=%v, want %+v", got, ok, err, want)
	}
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := New(p).Load(); err == nil {
		t.Fatal("a corrupt file loaded instead of refusing")
	}
}
