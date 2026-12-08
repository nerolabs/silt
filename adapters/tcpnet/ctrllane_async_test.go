package tcpnet

import (
	"net"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/identity"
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

// A PEER FLOODED WITH SMALL SENDS WHILE ITS LANE DIALS HOLDS A BOUNDED QUEUE, AND LOSES NOTHING.
//
// Past maxCtrlQueued the queue, and every small frame after it until the lane is up, take the
// shared conn. Every frame arrives; the ones that spilled arrive on the bulk lane before the
// handshake completes.
func TestALaneQueueIsBoundedAndSpillsToTheSharedConn(t *testing.T) {
	const handshake = 800 * time.Millisecond
	defer func(n int) { maxCtrlQueued = n }(maxCtrlQueued)
	maxCtrlQueued = 4
	lr := newLaneReader(t, 721, 1<<30)
	tr, loop := newTransport(t, 720)
	defer func() { tr.Close(); loop.Stop() }()
	tr.AddPeer(lr.id, lr.addr)
	if err := tr.Send(lr.id, ports.Message{Kind: ports.MsgStoreChunk, Data: make([]byte, 1<<10)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-lr.arrivals:
	case <-time.After(30 * time.Second):
		t.Fatal("the opening frame never arrived")
	}

	tr.ctrlDialDelay = handshake
	const sends = 20
	start := time.Now()
	for i := 0; i < sends; i++ {
		if err := tr.Send(lr.id, ports.Message{Kind: ports.MsgGetChainHead, Data: make([]byte, 100+i)}); err != nil {
			t.Fatal(err)
		}
	}
	if held := time.Since(start); held > handshake/8 {
		t.Fatalf("Send held its caller %v", held)
	}
	tr.mu.Lock()
	queued := 0
	if d := tr.ctrlDialing[lr.id]; d != nil {
		queued = len(d.frames)
	}
	tr.mu.Unlock()
	if queued > maxCtrlQueued {
		t.Fatalf("the pending lane holds %d frames, past its bound of %d", queued, maxCtrlQueued)
	}
	var early, onBulk int
	for got := 0; got < sends; got++ {
		select {
		case a := <-lr.arrivals:
			if a.lane == alpnBulk {
				onBulk++
			}
			if a.at.Sub(start) < handshake {
				early++
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("only %d of %d small frames arrived: the bound dropped frames", got, sends)
		}
	}
	t.Logf("%d sends, bound %d: %d took the shared conn, %d arrived before the lane's handshake", sends, maxCtrlQueued, onBulk, early)
	if onBulk < sends-maxCtrlQueued || early < sends-maxCtrlQueued {
		t.Fatalf("past the bound, frames must spill to the shared conn at once: %d on bulk, %d before the handshake", onBulk, early)
	}
}

// QUEUED LANE FRAMES WHOSE FALLBACK ALSO FAILS ARE REPORTED UNDELIVERABLE, EACH AS ITS MESSAGE.
//
// The lane dial fails (the peer's port refuses), the queued frames go to the shared conn, and that
// fails too (the same port): every one is reported, with its RID and kind, as the undeliverable
// reporter promises, rather than dropped with nothing said.
func TestQueuedLaneFramesThatCannotBeDeliveredAreReported(t *testing.T) {
	tr, loop := newTransport(t, 730)
	defer func() { tr.Close(); loop.Stop() }()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := l.Addr().String()
	l.Close()
	peer := identity.FromSeed(731).NodeID()
	tr.AddPeer(peer, refused)
	reports := make(chan ports.Undeliverable, 8)
	tr.SetOnUndeliverable(func(u ports.Undeliverable) { reports <- u })

	pair := tr.lookupAddrs(peer)
	tr.mu.Lock()
	tr.ctrlDialing[peer] = &ctrlDial{pair: pair, frames: []queuedFrame{
		{b: make([]byte, 64), tag: frameTag{rid: 41, kind: ports.MsgFindNode}},
		{b: make([]byte, 64), tag: frameTag{rid: 42, kind: ports.MsgFindNode}},
	}}
	tr.mu.Unlock()
	tr.dialCtrlLane(peer, pair.direct)

	got := map[uint64]bool{}
	for len(got) < 2 {
		select {
		case u := <-reports:
			if u.To != peer || u.Kind != ports.MsgFindNode {
				t.Fatalf("unexpected report %+v", u)
			}
			got[u.RID] = true
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d of 2 queued frames were reported undeliverable (%v)", len(got), got)
		}
	}
	if !got[41] || !got[42] {
		t.Fatalf("reports named the wrong messages: %v", got)
	}
}
