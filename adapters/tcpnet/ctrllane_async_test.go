package tcpnet

import (
	"testing"
	"time"

	"github.com/nerolabs/silt/ports"
)

// A CONTROL LANE COMING UP NEVER HOLDS THE SENDER'S THREAD, AND ITS FRAMES STILL RIDE IT IN ORDER.
//
// Send is called on the node's event loop. The lane's dial is a TCP connect plus a TLS handshake,
// two or three round trips: under nightly-netem's loss arm (120 ms each way) the dial held the node
// thread 0.6 to 1.4 s per new peer, 29 times in one drill. Here the handshake is held 800 ms. Three
// small frames sent while it is pending return at once, then arrive on the control lane, not
// behind the bulk conn, in the order they were sent.
func TestAControlLaneComingUpNeverHoldsTheSender(t *testing.T) {
	const handshake = 800 * time.Millisecond
	lr := newLaneReader(t, 711, 1<<30)
	tr, loop := newTransport(t, 710)
	defer func() { tr.Close(); loop.Stop() }()
	tr.AddPeer(lr.id, lr.addr)

	// The bulk conversation first: the lane is supplementary, never the first contact.
	if err := tr.Send(lr.id, ports.Message{Kind: ports.MsgStoreChunk, Data: make([]byte, 1<<10)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-lr.arrivals:
	case <-time.After(30 * time.Second):
		t.Fatal("the opening frame never arrived")
	}

	tr.ctrlDialDelay = handshake
	sizes := []int{100, 140, 180}
	start := time.Now()
	for _, n := range sizes {
		if err := tr.Send(lr.id, ports.Message{Kind: ports.MsgGetChainHead, Data: make([]byte, n)}); err != nil {
			t.Fatal(err)
		}
	}
	held := time.Since(start)
	t.Logf("three small sends returned in %v while the lane's %v handshake was pending", held.Round(time.Microsecond), handshake)
	if held > handshake/8 {
		t.Fatalf("Send held its caller %v while the control lane came up: the dial ran on the sender's thread", held)
	}

	var got []laneArrival
	for len(got) < len(sizes) {
		select {
		case a := <-lr.arrivals:
			got = append(got, a)
		case <-time.After(30 * time.Second):
			t.Fatalf("only %d of %d small frames arrived", len(got), len(sizes))
		}
	}
	for i, a := range got {
		if a.lane != alpnCtrl {
			t.Fatalf("small frame %d rode %q, not the control lane: the frame that needed the lane went to the shared conn", i, a.lane)
		}
		if i > 0 && a.size <= got[i-1].size {
			t.Fatalf("small frames arrived out of order: sizes %d then %d", got[i-1].size, a.size)
		}
	}
	if first := got[0].at.Sub(start); first < handshake {
		t.Fatalf("the first small frame arrived %v in, before the lane's %v handshake could finish", first, handshake)
	}
}
