package sim

import (
	"bytes"
	"testing"

	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/crypto"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/core/pipeline"
)

// TestSmallNetworkPublishSurvivesAnyTwoOfFiveHosts is the degraded-placement case for the coded
// manifest. On five nodes, the 16 pieces of a stripe cannot sit on 16 hosts, so "any 6 of 16
// pieces" says nothing about hosts here. What placement does give a small network is copies: each
// manifest piece and data shard is held by several nodes. The publish must succeed, and the file
// must still read, publisher included in the losses, after ANY two of the five hosts are gone.
func TestSmallNetworkPublishSurvivesAnyTwoOfFiveHosts(t *testing.T) {
	const nodes = 5
	for a := 0; a < nodes; a++ {
		for b := a + 1; b < nodes; b++ {
			cl := NewCluster(31, nodes, simnet.DefaultConfig(), node.DefaultConfig())
			pub := cl.Nodes[0]
			data := make([]byte, 64<<10)
			cl.rng.Read(data)
			h, err := pipeline.Add(bgCtx, pub.Store(), cl.Registry, bytes.NewReader(data),
				pipeline.Options{ChunkSize: 1024, Mode: crypto.Convergent})
			if err != nil {
				t.Fatal(err)
			}
			entry, _, _ := cl.Registry.Lookup(bgCtx, h.Root)
			if l, err := pipeline.ParseManifestLayout(entry); err != nil || !l.Coded {
				t.Fatalf("premise: a coded manifest (coded=%v err=%v)", l.Coded, err)
			}
			m, err := pipeline.LoadFull(bgCtx, pub.Store(), entry, h)
			if err != nil {
				t.Fatal(err)
			}
			var derr error
			pub.Distribute(entry, m, false, func(_ int, e error) { derr = e })
			cl.Sched.Run()
			if derr != nil {
				t.Fatalf("a five-node network refused the publish: %v", derr)
			}

			cl.Net.Kill(cl.Nodes[a].ID())
			cl.Net.Kill(cl.Nodes[b].ID())
			r := 0
			for r == a || r == b {
				r++
			}
			var out bytes.Buffer
			var gerr error
			got := false
			cl.Nodes[r].NetGet(cl.Registry, h, &out, func(err error) { gerr, got = err, true })
			cl.Sched.Run()
			if !got || gerr != nil || !bytes.Equal(out.Bytes(), data) {
				t.Fatalf("nodes %d and %d gone: node %d's read got=%v err=%v match=%v", a, b, r, got, gerr, bytes.Equal(out.Bytes(), data))
			}
		}
	}
}
