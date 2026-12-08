package bond

import (
	"os"
	"testing"
	"time"
)

// TestStackedSealTimeMeasure times sealing layer 0 and layer 1 (with expander reads into layer 0)
// of a 64 MiB plot held in memory, to size L against the floor box. Set SILT_MEASURE=1 to run.
func TestStackedSealTimeMeasure(t *testing.T) {
	if os.Getenv("SILT_MEASURE") == "" {
		t.Skip("measurement: set SILT_MEASURE=1")
	}
	pk := []byte("validator-key-A")
	const size = 64 << 20
	st := newMemLayers(size, true)
	d0, _ := st.Layer(0)
	start := time.Now()
	c0, err := SealLayer(pk, size, 4, 0, 0, nil, d0, sealWindowBytes)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Since(start)
	d1, _ := st.Layer(1)
	start = time.Now()
	if _, err := SealLayer(pk, size, 4, 0, 1, c0, d1, sealWindowBytes); err != nil {
		t.Fatal(err)
	}
	t1 := time.Since(start)
	gb := float64(1<<30) / float64(size)
	t.Logf("64 MiB: layer 0 %v (%.0f MB/s), layer 1 %v (%.0f MB/s); per 1.08 GB: layer 0 %.0fs, upper layers %.0fs each",
		t0, float64(size)/t0.Seconds()/1e6, t1, float64(size)/t1.Seconds()/1e6, t0.Seconds()*gb*1.08, t1.Seconds()*gb*1.08)
}
