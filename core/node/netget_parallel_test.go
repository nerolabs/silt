package node

import (
	"bytes"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// TestAFullFetchLooksUpItsColumnsInParallel: a whole-file fetch resolves its data columns at
// the same time, as a ranged read does, so it takes about as long as one column — not one
// column per data shard in a row. A fresh consumer each time, so neither run starts with the
// manifest cached; elapsed time is the simulated network's.
func TestAFullFetchLooksUpItsColumnsInParallel(t *testing.T) {
	r := newNetgetRig(t)

	// Elapsed is read in each fetch's own callback: sched.Run keeps going until every background
	// timer has fired, so the clock after it says nothing about the fetch.
	one, _ := rangeConsumer(r, 3971)
	var rangeOut bytes.Buffer
	var rangeErr error
	var oneCol ports.Time
	t0 := r.sched.Now()
	one.NetGetRange(r.reg, r.h, 0, 10, &rangeOut, func(e error) { rangeErr, oneCol = e, r.sched.Now()-t0 })
	r.sched.Run()
	if rangeErr != nil || oneCol == 0 || !bytes.Equal(rangeOut.Bytes(), r.data[:10]) {
		t.Fatalf("the one-column range: err=%v elapsed=%v", rangeErr, oneCol)
	}

	full, _ := rangeConsumer(r, 3972)
	var out bytes.Buffer
	var err error
	var whole ports.Time
	t1 := r.sched.Now()
	full.NetGet(r.reg, r.h, &out, func(e error) { err, whole = e, r.sched.Now()-t1 })
	r.sched.Run()
	if err != nil || whole == 0 {
		t.Fatalf("NetGet: err=%v elapsed=%v", err, whole)
	}
	if !bytes.Equal(out.Bytes(), r.data) {
		t.Fatal("the whole file came back wrong")
	}
	if r.m.K < 4 {
		t.Fatalf("FIXTURE: %d data columns is too few to tell parallel from serial", r.m.K)
	}
	// Serial would cost about K one-column fetches. Parallel costs about one, plus the time to
	// move more shards; three is generous for that and far below K.
	if whole > 3*oneCol {
		t.Fatalf("a full fetch took %v, a one-column range %v: %.1fx, as if its %d columns were looked up one after another",
			ports.Duration(whole), ports.Duration(oneCol), float64(whole)/float64(oneCol), r.m.K)
	}
	t.Logf("one column %v; whole file (%d data columns) %v", ports.Duration(oneCol), r.m.K, ports.Duration(whole))
}
