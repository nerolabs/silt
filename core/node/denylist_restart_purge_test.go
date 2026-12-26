package node

// AN OPERATOR TAKEDOWN THAT REPORTS SUCCESS MUST HAVE DELETED THE BYTES.
//
// The operator workflow for `-denylist` is: write the list, RESTART the daemon. On that
// path the node's resident chunk index (proofMeta) is rebuilt by StartProofReload, which
// is deliberately ASYNC — a synchronous scan of a large store held the relay and registry
// listeners down for minutes per restart. EnforceDenylist sweeps that same index. Run at
// config time it therefore swept a map the scan had not filled yet: it purged NOTHING,
// printed "denylist: honoring N denied root(s)", and left every denied byte on disk.
//
// WHY THE RACE WAS PERMANENT RATHER THAN SELF-CORRECTING. The async scan is safe for the
// re-announce path because an announce that races it self-corrects on the next reprovide
// sweep. The denylist purge is a ONE-SHOT sweep. It has no next sweep, so a miss is
// forever — and the miss is silent, because purging zero chunks is indistinguishable from
// having nothing to purge.
//
// The second casualty was quieter. chunkDenied reads the same index and returns
// ok && denied, so an ABSENT entry reads as NOT DENIED — and AnnounceHeld skips
// advertising only what chunkDenied reports. With an empty index a restarted node
// re-announced the taken-down chunks to the DHT.
//
// PURGING FROM THE CALLBACK DOES NOT, BY ITSELF, FIX THAT SECOND HALF. The startup
// AnnounceHeld runs BEFORE any reload batch, so it still advertises from a cold index no
// matter when the purge runs. Closing it takes a second announce AFTER the index is
// resident, ordered after the purge — see announce_after_reload_test.go, which holds that
// half. This file holds the deletion.

import (
	"context"
	"errors"
	"testing"

	"github.com/nerolabs/silt/adapters/diskproofs"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/denylist"
	"github.com/nerolabs/silt/ports"
)

// restartedHolder rebuilds the state a daemon comes back up with: chunks already on disk
// from a previous run, their proofs in the backing store, and a COLD resident index.
func restartedHolder(t *testing.T, deniedRoot ports.Hash, denied, clean int) (*Node, *simclock.Scheduler, []ports.ChunkID) {
	t.Helper()
	ds, err := diskproofs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := memstore.New()
	var deniedIDs []ports.ChunkID

	put := func(i int, root ports.Hash, denied bool) {
		data := []byte{byte(i), byte(i >> 8), 0xAB}
		c := ports.Chunk{ID: ports.HashBytes(data), Data: data}
		if err := store.Put(bg(), c); err != nil {
			t.Fatal(err)
		}
		if err := ds.Put(c.ID, ports.StorageProof{Root: root, Index: i % 8, Total: 8, Column: i % 4}); err != nil {
			t.Fatal(err)
		}
		if denied {
			deniedIDs = append(deniedIDs, c.ID)
		}
	}
	for i := 0; i < denied; i++ {
		put(i, deniedRoot, true)
	}
	for i := 0; i < clean; i++ {
		var other ports.Hash
		other[0], other[1] = 0xEE, byte(i)
		put(1000+i, other, false)
	}

	var id ports.NodeID
	id[0] = 9
	sched := simclock.New()
	net := simnet.New(sched, 11, simnet.DefaultConfig())
	nd := New(id, DefaultConfig(), sched, net.Endpoint(id), store)
	nd.SetProofStore(ds)
	return nd, sched, deniedIDs
}

// TestDenylistPurgesOnRestartOnceTheIndexIsResident is the rule. The daemon applies the
// list while the index is still cold; the bytes must still be gone.
func TestDenylistPurgesOnRestartOnceTheIndexIsResident(t *testing.T) {
	var deniedRoot ports.Hash
	deniedRoot[0] = 0x77
	const deniedChunks, cleanChunks = 6, 5
	nd, sched, deniedIDs := restartedHolder(t, deniedRoot, deniedChunks, cleanChunks)

	dl := denylist.New()
	dl.Add(deniedRoot)
	nd.SetDenylist(dl)

	// The daemon's shape: the purge is hung off reload completion, and the list is set
	// during the same synchronous startup, before the loop turns.
	purged := 0
	nd.StartProofReload(func() { purged = nd.EnforceDenylist() })

	// A sweep at CONFIG TIME — the defect — sees a cold index and finds nothing.
	if got := nd.EnforceDenylist(); got != 0 {
		t.Fatalf("setup: the index should still be cold before the loop runs, but a sweep "+
			"already found %d chunks; this test would not be exercising the restart race", got)
	}

	for i := 0; i < 4000 && purged == 0; i++ {
		if !sched.Step() {
			break
		}
	}

	if purged != deniedChunks {
		t.Fatalf("THE TAKEDOWN PURGED %d OF %d DENIED CHUNKS.\n"+
			"  An operator who writes a denylist and restarts is told the list is being honored.\n"+
			"  If the purge swept the resident index before the async scan filled it, the denied\n"+
			"  bytes are still on disk and the operator has no way to see it: purging zero is\n"+
			"  indistinguishable from having nothing to purge.", purged, deniedChunks)
	}
	for _, id := range deniedIDs {
		if _, err := nd.store.Get(bg(), id); err == nil {
			t.Fatalf("denied chunk %s is STILL IN THE STORE after a reported purge", id)
		}
		if _, ok := nd.proofMeta[id]; ok {
			t.Fatalf("denied chunk %s still has resident metadata, so the node will keep "+
				"answering for it", id)
		}
	}
}

// TestDenylistPurgeSparesEverythingElse is the vacuity guard. A purge that deleted the
// whole store would satisfy the rule above and destroy the node.
func TestDenylistPurgeSparesEverythingElse(t *testing.T) {
	var deniedRoot ports.Hash
	deniedRoot[0] = 0x77
	const deniedChunks, cleanChunks = 3, 7
	nd, sched, _ := restartedHolder(t, deniedRoot, deniedChunks, cleanChunks)

	dl := denylist.New()
	dl.Add(deniedRoot)
	nd.SetDenylist(dl)
	done := false
	nd.StartProofReload(func() { nd.EnforceDenylist(); done = true })
	for i := 0; i < 4000 && !done; i++ {
		if !sched.Step() {
			break
		}
	}

	ids, err := nd.store.List(bg())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != cleanChunks {
		t.Fatalf("store holds %d chunks after the takedown, want the %d undenied ones — a "+
			"takedown that removes content it was not given is an outage, not a defence",
			len(ids), cleanChunks)
	}
}

// TestUndeniedRestartPurgesNothing is the positive control on the other axis: the
// completion callback must not become a general-purpose chunk shredder.
func TestUndeniedRestartPurgesNothing(t *testing.T) {
	var deniedRoot, unrelated ports.Hash
	deniedRoot[0] = 0x77
	unrelated[0] = 0x12 // a list naming a root this node never held
	nd, sched, _ := restartedHolder(t, deniedRoot, 4, 4)

	dl := denylist.New()
	dl.Add(unrelated)
	nd.SetDenylist(dl)
	purged, done := 0, false
	nd.StartProofReload(func() { purged = nd.EnforceDenylist(); done = true })
	for i := 0; i < 4000 && !done; i++ {
		if !sched.Step() {
			break
		}
	}
	if purged != 0 {
		t.Fatalf("purged %d chunks for a root this node never held", purged)
	}
	ids, _ := nd.store.List(bg())
	if len(ids) != 8 {
		t.Fatalf("store holds %d chunks, want all 8 untouched", len(ids))
	}
}

// Until the index is loaded the purge has not run, so the denied bytes are still in the store. The
// node must already refuse them.
func TestATakenDownPieceIsRefusedWhileTheIndexLoads(t *testing.T) {
	var deniedRoot ports.Hash
	deniedRoot[0] = 0x77
	nd, _, deniedIDs := restartedHolder(t, deniedRoot, 2, 1)
	dl := denylist.New()
	dl.Add(deniedRoot)
	nd.SetDenylist(dl)
	nd.StartProofReload(nil)
	if len(nd.proofMeta) != 0 {
		t.Fatal("setup: the index is already loaded")
	}
	for _, id := range deniedIDs {
		if !nd.announceDenied(id) {
			t.Fatalf("piece %s of a taken-down file is announced before the index has loaded", id)
		}
		if !nd.chunkDenied(id) || nd.holdsKey(ports.Hash(id)) {
			t.Fatalf("piece %s of a taken-down file is still offered before the index has loaded", id)
		}
	}
}

// A consume-only node refuses every fetch, so it must not say that it holds a piece.
func TestAConsumeOnlyNodeClaimsNoPiece(t *testing.T) {
	nd, _, ids := restartedHolder(t, ports.Hash{0x77}, 1, 0)
	if !nd.holdsKey(ports.Hash(ids[0])) {
		t.Fatal("setup: the node should hold the piece")
	}
	nd.SetFreeload(true)
	if nd.holdsKey(ports.Hash(ids[0])) {
		t.Fatal("a node that refuses to serve named itself as a provider")
	}
}

// A node with no list of its own announces what it holds while the index loads, as any node does.
func TestANodeWithoutADenylistAnnouncesWhileTheIndexLoads(t *testing.T) {
	nd, _, ids := restartedHolder(t, ports.Hash{0x77}, 1, 0)
	nd.StartProofReload(nil)
	if nd.announceDenied(ids[0]) {
		t.Fatal("a node that takes nothing down withheld a piece")
	}
}

type undeletable struct{ ports.ChunkStore }

func (undeletable) Delete(context.Context, ports.ChunkID) error { return errors.New("read-only disk") }

type undeletableProofs struct{ ports.ProofStore }

func (undeletableProofs) Delete(ports.ChunkID) error { return errors.New("read-only disk") }

type unreadableProofs struct{ ports.ProofStore }

func (unreadableProofs) Get(ports.ChunkID) (ports.StorageProof, bool, error) {
	return ports.StorageProof{}, false, errors.New("disk error")
}

// A proof the load can't read leaves its piece's file unknown. The purge can't find the piece, so it
// is still in the store, and a node that takes files down must not offer it.
func TestAPieceWhoseProofCannotBeReadIsWithheld(t *testing.T) {
	deniedRoot := ports.Hash{0x77}
	nd, sched, ids := restartedHolder(t, deniedRoot, 1, 0)
	readable := nd.proofs
	nd.proofs = unreadableProofs{readable}
	dl := denylist.New()
	dl.Add(deniedRoot)
	nd.SetDenylist(dl)
	loaded := false
	nd.StartProofReload(func() { loaded = true })
	for i := 0; i < 4000 && !loaded; i++ {
		sched.Step()
	}
	if !loaded || nd.proofsLoading {
		t.Fatal("setup: the load did not finish")
	}
	if !nd.chunkDenied(ids[0]) || !nd.announceDenied(ids[0]) {
		t.Fatal("a piece whose file is unknown is offered by a node that takes files down")
	}
	// A deletion that fails leaves the piece in the store, so it stays withheld.
	kept, held := nd.store, nd.proofs
	nd.store, nd.proofs = undeletable{kept}, unreadableProofs{undeletableProofs{readable}}
	nd.dropHosted(ids[0])
	if !nd.chunkDenied(ids[0]) {
		t.Fatal("a failed deletion ended the withholding of a piece that is still here")
	}
	nd.store, nd.proofs = kept, held
	// The proof reads after all and names a file taken down: withheld, and the next sweep purges it.
	nd.proofs = readable
	if !nd.chunkDenied(ids[0]) || !nd.announceDenied(ids[0]) {
		t.Fatal("a taken-down piece whose proof was read late is offered")
	}
	nd.retryUnreadProofs()
	if ok, _ := nd.store.Has(bg(), ids[0]); ok || len(nd.proofMeta) != 0 {
		t.Fatal("the sweep left a taken-down piece whose proof was read late")
	}
}

// Once its proof reads, a piece this node may serve is announced again. A proof whose piece is gone
// is not indexed, or the node would name itself as holding it.
func TestARecoveredProofIsIndexedOnlyWithItsPiece(t *testing.T) {
	root := ports.Hash{0x77}
	nd, sched, ids := restartedHolder(t, root, 2, 0)
	readable := nd.proofs
	nd.proofs = unreadableProofs{readable}
	nd.SetDenylist(denylist.New())
	nd.denylist.Add(ports.Hash{0x99})
	loaded := false
	nd.StartProofReload(func() { loaded = true })
	for i := 0; i < 4000 && !loaded; i++ {
		sched.Step()
	}
	nd.retryUnreadProofs()
	if !loaded || !nd.announceDenied(ids[0]) {
		t.Fatal("setup: a proof that still can't be read should leave its piece withheld")
	}
	nd.proofs = readable
	if err := nd.store.Delete(bg(), ids[1]); err != nil {
		t.Fatal(err)
	}
	nd.retryUnreadProofs()
	if nd.announceDenied(ids[0]) || nd.proofMeta[ids[0]].Root != root {
		t.Fatal("a piece whose proof was read after all is still withheld")
	}
	if _, ok := nd.proofMeta[ids[1]]; ok {
		t.Fatal("a proof whose piece is gone was indexed")
	}
}

// A request that arrives while the index loads must not index the piece itself: a takedown could then
// purge it ahead of the load.
func TestARequestDuringTheLoadChangesNothing(t *testing.T) {
	nd, _, ids := restartedHolder(t, ports.Hash{0x77}, 1, 0)
	nd.StartProofReload(nil)
	if nd.chunkDenied(ids[0]) || len(nd.proofMeta) != 0 {
		t.Fatal("asking for a piece changed the index while it loads")
	}
}

type unlistableProofs struct {
	ports.ProofStore
	failures int
}

func (u *unlistableProofs) Keys() ([]ports.ChunkID, error) {
	if u.failures > 0 {
		u.failures--
		return nil, errors.New("disk error")
	}
	return u.ProofStore.Keys()
}

// A listing that fails is tried again. Otherwise the index never fills, and a node that takes files
// down withholds every piece it could not place.
func TestAFailedListingIsTriedAgain(t *testing.T) {
	deniedRoot := ports.Hash{0x77}
	nd, sched, ids := restartedHolder(t, deniedRoot, 1, 1)
	nd.proofs = &unlistableProofs{nd.proofs, 2}
	nd.SetDenylist(denylist.New())
	nd.denylist.Add(deniedRoot)
	calls := 0
	nd.StartProofReload(func() { calls++; nd.EnforceDenylist() })
	for i := 0; i < 4000 && nd.proofsLoading; i++ {
		sched.Step()
	}
	if nd.proofsLoading || calls != 2 {
		t.Fatalf("loading %v after %d calls, want the load over, reported at the failure and at the end", nd.proofsLoading, calls)
	}
	held, _ := nd.store.List(bg())
	if len(held) != 1 || held[0] == ids[0] || nd.announceDenied(held[0]) {
		t.Fatal("want the taken-down piece purged and the other one announced")
	}
}
