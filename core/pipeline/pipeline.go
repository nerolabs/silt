// Package pipeline is the M1 roundtrip: the full path from a byte stream
// to a published Merkle root and back.
//
//	Add: split → encrypt per chunk → hash → store → manifest → store
//	 manifest as chunks → publish root
//	Get: lookup root → fetch+verify manifest chunks → parse → verify the
//	 chunk list against the root → fetch+verify data chunks → decrypt
//	 → join → size check
//
// Everything speaks through ports; the pipeline neither knows nor cares
// whether the store is a map, a directory, or (later) a swarm of peers.
package pipeline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/nerolabs/silt/core/chunk"
	"github.com/nerolabs/silt/core/crypto"
	"github.com/nerolabs/silt/core/erasure"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/core/por"
	"github.com/nerolabs/silt/ports"
)

// DefaultChunkSize is the publish default: 256 KiB call 4, amended 4′. One chunk is one delivery credit
// (credit.DeliveryIncrementBytes, pinned in cmd/silt), a full-frame shard of it pays a repair-bounty base of
// exactly 1, and 256 KiB is the largest power of two at which a PoR audit still samples every block (p = 1.0; at
// 64 MiB p = 0.0076). The old comment's "64 MiB production minimum" was unenforced folklore: it would cut edge
// participation per 1 GiB object from 6,557 holders to 29. The manifest layer bounds the maximum at
// manifest.MaxChunkSize.
//
// The bounty ground was "a k = 10 stripe pays a base of exactly 10 (the D-S7 threshold
// of 36 stripe-retrievals per repair)" until 2026-09-12, when F1 re-based the price on
// the ONE shard the bounty's payee moves. The ground SURVIVES and tightens: 262,144 B is
// now the exact zero-bounty cliff, to within crypto.Overhead's 16 bytes, and the D-S7
// self-funding threshold is 3.60 stripe-retrievals per shard-repair at m̄ = 3. The other
// three grounds are untouched. RAISING this constant to widen that 16-byte margin is
// REFUSED: it moves the height-0 block hash (below). cmd/silt
// checkBountyDisclosureHeadroom refuses to start below it.
//
// It is a MAXIMUM frame size, not a fixed one. A frame that shares an erasure stripe with
// another frame is padded to it, because shards within a stripe must be equal-length; a
// single-frame object is framed at its padded length (DataFrameSize) and a single-frame
// manifest at its true length (ManifestFrameSize), and the length actually used travels
// in manifest.ChunkSize. A sealed manifest's length depends only on its chunk count and
// mode, never on the plaintext length (core/manifest/sealed.go).
//
// Changing this changes the root every NEW publish of the same bytes produces (convergent
// dedup does not span the boundary); core/genesis keeps its own 64 KiB chunk, and both of
// its frame derivations follow this file, so the height-0 block hash — which covers the
// entry's manifest chunk IDs — MOVED with 4′ (the manifest frame) and again with
// again with the data frame (the 2,042-byte manifesto is a single-frame
// object). Both moves are owner-accepted on the same ground — no live network exists —
// and core/genesis TestGenesisBlockHashIsPinned holds the literal, so it moves only by an
// explicit, recorded decision.
const DefaultChunkSize = 256 << 10

// getWindowChunks is about how many data chunks Get holds at once: 16 MB at the default size.
const getWindowChunks = 64

type Options struct {
	ChunkSize int
	Mode      crypto.Mode
	// UncodedManifest stores the sealed manifest as plain frames, the layout before the manifest
	// was erasure-coded (manifestcode.go). Only the genesis manifesto sets it: its entry is inside
	// the height-0 block whose hash every node checks against its saved chain, and every node
	// holds its chunks locally, so coding it would change that hash and add nothing.
	UncodedManifest bool
	// Erasure is the (k, n) code; zero value means DefaultParams.
	Erasure erasure.Params
	// Rand supplies key material for private mode. Injected, never
	// defaulted inside core: determinism under test is non-negotiable.
	Rand io.Reader
	// Publisher is recorded in the registry entry; required when the
	// registry is credit-gated, ignored otherwise.
	Publisher ports.NodeID
	// Token, when set, is a quorum-issued publish credential that authorizes
	// the entry WITHOUT a durable Publisher identity (T3, persona 14 / F1). Acquire it
	// (node.AcquireToken) before calling Add and pass it here; the entry then
	// carries the token instead of a publisher.
	Token *ports.PublishToken
	// ManifestFrameBytes fixes the frame size the sealed manifest is split at. 0 (the
	// default) DERIVES it — ManifestFrameSize(len(blob), ChunkSize): one true-length
	// frame when the manifest fits in one chunk. A non-zero value pins it: the pre-4′
	// padded framing is ManifestFrameBytes == ChunkSize (the dup-publish gate
	// reproduces it that way). The frame reaches the genesis block —
	// entry.ManifestChunks is inside what chain.Block.Hash covers — so changing the
	// derivation moves height-0 identity.
	ManifestFrameBytes int
}

// Add ingests r and returns the file's silt link: the Merkle root
// (its public name) plus the link key (the private capability). The link
// key is the hash of the plaintext manifest, so convergent content
// yields the same link every time — dedup extends all the way up to the
// handle you share.
//
// Add stages the content and publishes the registry entry in one shot —
// the right path for callers that don't distribute separately (local add,
// genesis, sim). A networked publish that scatters to peers should instead
// Stage, distribute, and publish only once distribution is confirmed, so a
// failed scatter never leaves a dangling registry entry — see Stage.
func Add(ctx context.Context, store ports.ChunkStore, reg ports.Registry, r io.Reader, opts Options) (link.Handle, error) {
	h, entry, err := Stage(ctx, store, r, opts)
	if err != nil {
		return link.Handle{}, err
	}
	if err := reg.Publish(ctx, entry); err != nil {
		return link.Handle{}, fmt.Errorf("add: publish: %w", err)
	}
	return h, nil
}

// Stage ingests r and stores every chunk plus the sealed manifest, then
// returns the file's handle and the registry entry that names it — WITHOUT
// publishing. The caller publishes (reg.Publish) only after confirming the
// content is distributed, so a loud placement failure never leaves a
// dangling registry entry pointing at content that isn't actually placed
// (register-after-distribute / tenet S5). The returned entry carries
// the manifest-chunk pointers, so the caller can LoadFull and Distribute
// straight from it without a registry round-trip.
func Stage(ctx context.Context, store ports.ChunkStore, r io.Reader, opts Options) (link.Handle, ports.Entry, error) {
	if opts.ChunkSize == 0 {
		opts.ChunkSize = DefaultChunkSize
	}
	if opts.Erasure == (erasure.Params{}) {
		opts.Erasure = erasure.DefaultParams
	}
	if err := opts.Erasure.Validate(); err != nil {
		return link.Handle{}, ports.Entry{}, fmt.Errorf("add: %w", err)
	}
	// STREAMING: the file is read one frame at a time and coded one stripe at a time, so a
	// publish holds one stripe (K frames and its parity), never the file. Frame size and file
	// size are known only once the stream ends, so they are filled in then; nothing before
	// the manifest is marshalled reads them.
	m := &manifest.Manifest{
		Version: manifest.Version,
		Mode:    string(opts.Mode),
		K:       opts.Erasure.K,
		N:       opts.Erasure.N,
	}
	var err error

	var fileKey [crypto.KeySize]byte
	if opts.Mode == crypto.Private {
		if opts.Rand == nil {
			return link.Handle{}, ports.Entry{}, fmt.Errorf("add: private mode requires an injected randomness source")
		}
		fileKey, err = crypto.NewFileKey(opts.Rand)
		if err != nil {
			return link.Handle{}, ports.Entry{}, err
		}
		m.FileKey = fileKey[:]
	}

	p := opts.Erasure
	var stripe [][]byte // the ciphertext of the stripe being filled
	var parityRoots [][]byte
	stripes := 0
	flush := func() error {
		if len(stripe) == 0 {
			return nil
		}
		parity, err := erasure.EncodeStripe(p, stripe)
		if err != nil {
			return fmt.Errorf("add: encoding stripe %d: %w", stripes, err)
		}
		for q, shard := range parity {
			c := ports.NewChunk(shard)
			if err := store.Put(ctx, c); err != nil {
				return fmt.Errorf("add: storing parity %d of stripe %d: %w", q, stripes, err)
			}
			m.Parity = append(m.Parity, idBytes(c.ID))
			proot := por.ShardRoot(shard, por.SpotLeafBytes)
			parityRoots = append(parityRoots, proot[:])
		}
		stripe, stripes = nil, stripes+1
		return nil
	}
	sealFrame := func(i int, frame []byte) error {
		var ct []byte
		switch opts.Mode {
		case crypto.Convergent:
			var secret [crypto.SecretSize]byte
			ct, secret, err = crypto.ConvergentEncrypt(frame)
			if err != nil {
				return fmt.Errorf("add: chunk %d: %w", i, err)
			}
			m.ChunkSecrets = append(m.ChunkSecrets, secret[:])
		case crypto.Private:
			ct, err = crypto.PrivateEncrypt(fileKey, uint64(i), frame)
			if err != nil {
				return fmt.Errorf("add: chunk %d: %w", i, err)
			}
		default:
			return fmt.Errorf("add: unknown mode %q", opts.Mode)
		}
		c := ports.NewChunk(ct)
		if err := store.Put(ctx, c); err != nil {
			return fmt.Errorf("add: storing chunk %d: %w", i, err)
		}
		m.Chunks = append(m.Chunks, idBytes(c.ID))
		// Commit the shard's spot-check tree beside its ID. The root is a
		// function of the ciphertext alone, so it is computed here, where the
		// ciphertext exists, and never recomputed from a shard a peer supplied.
		root := por.ShardRoot(ct, por.SpotLeafBytes)
		m.ShardRoots = append(m.ShardRoots, root[:])
		if stripe = append(stripe, ct); len(stripe) == p.K {
			return flush()
		}
		return nil
	}
	frameBytes, frames := 0, 0
	if err := splitFileEach(r, opts.ChunkSize, func(frame []byte) error {
		if frames == 0 {
			// The frame size the file was ACTUALLY split at, read off the artifact rather than
			// re-decided: frames are equal-length, so frame 0's length is the geometry. It
			// equals opts.ChunkSize except for a single-frame object, framed at its Padmé
			// length; the stripe, the PoR auditor and the repair judge all read this field.
			frameBytes = len(frame)
		}
		m.FileSize += int64(frameLen(frame))
		frames++
		return sealFrame(frames-1, frame)
	}); err != nil {
		return link.Handle{}, ports.Entry{}, fmt.Errorf("add: %w", err)
	}
	if frames == 0 {
		frameBytes = opts.ChunkSize
	}
	m.ChunkSize = int64(frameBytes)
	// Filler frames bring the frame COUNT up to the object's Padmé class, as the frame
	// LENGTH already is for a single-frame object (DataFrameSize). They carry a zero-length
	// header, so Join writes nothing for them, and a payload no one without the content can
	// tell from real data — see fillerSeed.
	if want := FrameCount(m.FileSize, opts.ChunkSize); want > frames {
		seed := fillerSeed(opts.Mode, fileKey, m.ChunkSecrets, m.FileSize)
		for i := frames; i < want; i++ {
			if err := sealFrame(i, fillerFrame(seed, uint64(i), frameBytes)); err != nil {
				return link.Handle{}, ports.Entry{}, err
			}
		}
	}

	// Erasure-code the ciphertext stream: each stripe of k chunks gains
	// n-k parity shards, stored like any other chunk.
	//
	// Parity roots accumulate separately and are appended after the loop,
	// because ShardRoots is aligned with Leaves() — every data shard, then
	// every parity shard — and the parity IDs only reach that order at the
	// end.
	if err := flush(); err != nil { // the final, possibly short, stripe
		return link.Handle{}, ports.Entry{}, err
	}

	m.ShardRoots = append(m.ShardRoots, parityRoots...)
	if len(m.ShardRoots) > 0 {
		// A zero-byte object has no shards, so it has nothing to commit and no
		// geometry to commit it at. The manifest refuses a declared leaf width with
		// no roots beneath it rather than carrying a number that describes nothing.
		m.LeafBytes = por.SpotLeafBytes
	}

	root := m.Root()

	// The manifest is sealed before it touches storage: the link key is
	// the hash of the plaintext manifest (deterministic, content-bound),
	// and the stored blob is ciphertext twice over — layout under the
	// layout key, decryption material boxed under the content key.
	// Infrastructure hosts noise describing noise.
	mbytes, err := m.Marshal()
	if err != nil {
		return link.Handle{}, ports.Entry{}, fmt.Errorf("add: %w", err)
	}
	h := link.Handle{Root: root, Key: ports.HashBytes(mbytes)}
	blob, err := manifest.Seal(m, h.LayoutKey(), h.ContentKey())
	if err != nil {
		return link.Handle{}, ports.Entry{}, fmt.Errorf("add: sealing manifest: %w", err)
	}
	frame := opts.ManifestFrameBytes
	if frame <= 0 {
		frame = ManifestFrameSize(len(blob), opts.ChunkSize)
	}
	mframes, err := chunk.Split(bytes.NewReader(blob), frame)
	if err != nil {
		return link.Handle{}, ports.Entry{}, fmt.Errorf("add: chunking manifest: %w", err)
	}
	var manifestIDs []ports.ChunkID
	for i, f := range mframes {
		c := ports.NewChunk(f)
		if err := store.Put(ctx, c); err != nil {
			return link.Handle{}, ports.Entry{}, fmt.Errorf("add: storing manifest chunk %d: %w", i, err)
		}
		manifestIDs = append(manifestIDs, c.ID)
	}
	// The manifest is coded like the data, so any 10 of every 16 of its pieces rebuild it
	// (manifestcode.go).
	if !opts.UncodedManifest {
		if manifestIDs, err = codeManifestFrames(ctx, store, mframes, manifestIDs); err != nil {
			return link.Handle{}, ports.Entry{}, fmt.Errorf("add: %w", err)
		}
	}

	entry := ports.Entry{
		Root:           root,
		ManifestChunks: manifestIDs,
		// The PADDED payload capacity of the stored frames, never m.FileSize: the entry is
		// committed where anyone reads it, so it publishes exactly what the shards' own
		// lengths and count already show a holder, and the plaintext length stays sealed.
		FileSize:  PublishedSize(len(m.Chunks), frameBytes),
		Publisher: opts.Publisher,
		Token:     opts.Token,
	}
	// Deliberately NOT published here: the caller registers it after
	// distribution is confirmed (Add does so immediately; a networked
	// publish waits for a successful scatter) — see
	return h, entry, nil
}

// RegisterAfterDistribute publishes a staged entry to reg only when the
// scatter it names actually succeeded. It is the single gate every networked
// publish (swarm add, the daemon UI) runs from its Distribute callback,
// passing the placement count and error Distribute reported:
//
//	nd.Distribute(entry, m, false, porKey, func(placed int, derr error) {
//	 n, err:= pipeline.RegisterAfterDistribute(ctx, reg, entry, placed, derr)
//
//
//
//	})
//
// On a failed scatter (derr != nil) the registry is left untouched and the
// scatter error is returned, so a loud placement failure never leaves a
// dangling entry that names content the swarm can't actually serve
// (register-after-distribute / tenet S5). Only on a confirmed scatter is
// the entry published — and any publish error is surfaced too, never
// swallowed. Extracting the gate here means both call sites share one tested
// decision instead of duplicating "publish iff derr == nil" by hand.
func RegisterAfterDistribute(ctx context.Context, reg ports.Registry, entry ports.Entry, placed int, derr error) (int, error) {
	if derr != nil {
		return placed, derr // failed scatter → registry untouched
	}
	return placed, reg.Publish(ctx, entry) // confirmed scatter → register now
}

// Get retrieves the file named by root and writes it to w. Every chunk
// is hash-verified on receipt, and the manifest's chunk list is verified
// against the root before any data is fetched — the registry entry
// itself is treated as untrusted routing metadata.
//
// The file is read, decrypted and written a window at a time, so a large one is never whole in
// memory. Each window is verified before it is written, and an error can therefore leave a correct
// prefix in w: a caller must not present w as the file unless Get returns nil.
func Get(ctx context.Context, store ports.ChunkStore, reg ports.Registry, h link.Handle, w io.Writer) error {
	entry, ok, err := reg.Lookup(ctx, h.Root)
	if err != nil {
		return fmt.Errorf("get: %w", err)
	}
	if !ok {
		return fmt.Errorf("get %s: %w", h.Root, ports.ErrNoSuchEntry)
	}

	m, err := LoadFull(ctx, store, entry, h)
	if err != nil {
		return fmt.Errorf("get: %w", err)
	}
	// The critical check: the manifest we fetched must actually be the
	// one the root names. A registry (or store) pointing us at a
	// different manifest is caught right here.
	if m.Root() != h.Root {
		return fmt.Errorf("get: manifest root %s does not match requested root %s", m.Root(), h.Root)
	}

	mode, err := crypto.ParseMode(m.Mode)
	if err != nil {
		return fmt.Errorf("get: %w", err)
	}
	var fileKey [crypto.KeySize]byte
	if mode == crypto.Private {
		copy(fileKey[:], m.FileKey)
	}

	counter := &countingWriter{w: w}
	joiner := chunk.NewJoiner(counter)
	window := getWindowChunks
	if m.K > 0 {
		window = max(1, getWindowChunks/m.K) * m.K // whole stripes, so none is rebuilt twice
	}
	for first := 0; first < len(m.ChunkIDs()); first += window {
		ctChunks, err := fetchDataRange(ctx, store, m, first, min(first+window, len(m.ChunkIDs()))-1)
		if err != nil {
			return fmt.Errorf("get: %w", err)
		}
		frames := make([][]byte, 0, len(ctChunks))
		for k, ct := range ctChunks {
			i := first + k
			var pt []byte
			switch mode {
			case crypto.Convergent:
				var secret [crypto.SecretSize]byte
				copy(secret[:], m.ChunkSecrets[i])
				pt, err = crypto.ConvergentDecrypt(ct, secret)
			case crypto.Private:
				pt, err = crypto.PrivateDecrypt(fileKey, uint64(i), ct)
			}
			if err != nil {
				return fmt.Errorf("get: chunk %d: %w", i, err)
			}
			frames = append(frames, pt)
		}
		if err := joiner.Add(frames); err != nil {
			return fmt.Errorf("get: %w", err)
		}
	}
	if counter.n != m.FileSize {
		return fmt.Errorf("get: reassembled %d bytes, manifest says %d", counter.n, m.FileSize)
	}
	return nil
}

// DataFrameSize is the frame size an object of objectBytes is split at, and it is THE
// rule. An object that fits in one frame is framed at the Padmé length (PaddedLength) of
// its frame — its bytes plus the header — capped at chunkSize; every larger object uses
// chunkSize. The frame is therefore a function of the object's size class and never of its
// exact length: the shard a holder stores, and the length the registry entry publishes,
// show the class. Padding the FRAME rather than the content is what keeps the classes
// whole at the one-frame boundary: Padmé never rounds past the next power of two, so at a
// power-of-two chunkSize (the default) the largest single-frame class ends exactly at a
// full frame instead of straddling the step to two frames.
//
// splitFile implements this over a STREAM, which cannot know the length ahead, so the two
// must be driven against each other rather than trusted to agree —
// TestDataFrameSizeIsWhatStageCommits does that over the boundary. cmd/silt reads it to
// price a publish before staging it (the repair bounty is computed on the shard that gets
// stored, not on the chunk size that was asked for).
func DataFrameSize(objectBytes, chunkSize int) int {
	if objectBytes <= 0 {
		// An empty object has no frames at all (chunk.Split returns none), so it stores
		// no chunk and no shard and Stage keeps the asked-for geometry. Returning
		// HeaderSize here described a 8-byte frame that is never written, and cmd/silt
		// priced a repair of it — `silt add` on an empty file warned about a 24-byte
		// shard that does not exist.
		return chunkSize
	}
	if objectBytes > chunkSize-chunk.HeaderSize {
		return chunkSize
	}
	return min(int(PaddedLength(int64(objectBytes+chunk.HeaderSize))), chunkSize)
}

// FrameCount is how many data frames an object of objectBytes is stored as: one when it
// fits in a single frame, else enough full frames to hold its Padmé length. Past one frame
// the class is taken over the content length, since every frame there is full. The frames
// past the ones the content fills are filler (fillerFrame), so the count, like the frame
// length, shows the object's Padmé class and not its exact length.
func FrameCount(objectBytes int64, chunkSize int) int {
	payload := int64(chunkSize - chunk.HeaderSize)
	switch {
	case objectBytes <= 0:
		return 0
	case objectBytes <= payload:
		return 1
	}
	p := PaddedLength(objectBytes)
	return int((p + payload - 1) / payload)
}

// PublishedSize is the size a registry entry carries for an object stored as frames
// data frames of frameBytes each: their total payload capacity. It is computed from the
// geometry alone, so it says nothing a holder of the shards cannot read off their
// lengths and count.
func PublishedSize(frames, frameBytes int) int64 {
	if frames == 0 {
		return 0
	}
	return int64(frames) * int64(frameBytes-chunk.HeaderSize)
}

// fillerDomain separates the filler keystream from every other use of the same key.
const fillerDomain = "silt/pipeline/filler-frame"

// fillerSeed is the key a file's filler frames are drawn from. It must make them
// deterministic in the content and indistinguishable from the real frames' ciphertext to
// anyone without the content. In private mode the file key does that. In convergent mode
// the seed is a hash of every real frame's convergent secret and the true length, so the
// same content always yields the same fillers (dedup still holds) while two different
// files never share one — an all-zero filler would encrypt to the same chunk everywhere
// and mark itself, and the object's true frame count with it.
func fillerSeed(mode crypto.Mode, fileKey [crypto.KeySize]byte, secrets [][]byte, size int64) [crypto.SecretSize]byte {
	if mode == crypto.Private {
		return crypto.DeriveKey(fileKey, fillerDomain)
	}
	h := sha256.New()
	h.Write([]byte(fillerDomain))
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(size))
	h.Write(n[:])
	for _, s := range secrets {
		h.Write(s)
	}
	var seed [crypto.SecretSize]byte
	copy(seed[:], h.Sum(nil))
	return seed
}

// fillerFrame is filler frame index of frameBytes: a zero-length header, which chunk.Join
// reads as no content, over a payload drawn from seed's keystream.
func fillerFrame(seed [crypto.SecretSize]byte, index uint64, frameBytes int) []byte {
	f := make([]byte, frameBytes)
	crypto.Keystream(seed, fillerDomain, index, f[chunk.HeaderSize:])
	return f
}

// splitFile frames the file's own bytes. It is chunk.Split with ONE exception: an object
// whose entire content fits in a single frame is framed at its padded length
// (DataFrameSize) instead of being padded up to chunkSize. Such a frame is ALONE in its
// erasure stripe, so nothing forces it to full length — equal-length shards are a
// within-stripe constraint — and the six parity shards are computed at that same length.
// A 1 KB object at the 256 KiB default stored 7 × 262,160 = 1,835,120 B of mostly zeros;
// it stores 7 × 1,048 B.
//
// Every OTHER object is framed at chunkSize: two or more frames share a stripe with each
// other, so the tail stays padded and chunk.Split does the whole job. The frame size
// travels in manifest.ChunkSize, so the audit, the repair judge and the reader all read
// the geometry that was used rather than the one that was asked for. It can legitimately
// be as small as 10 bytes (a 1-byte object commits ChunkSize = PaddedLength(9) = 10), so a
// consumer that divides by the field or assumes a floor must say so. Filler frames
// (FrameCount) are Stage's job, not this function's: they need the content key.
func splitFileEach(r io.Reader, chunkSize int, fn func([]byte) error) error {
	if chunkSize < chunk.MinChunkSize {
		return chunk.SplitEach(r, chunkSize, fn) // one place reports a bad chunk size
	}
	head := make([]byte, chunkSize-chunk.HeaderSize)
	n, err := io.ReadFull(r, head)
	switch {
	case err == io.EOF:
		return nil // empty input yields zero frames, exactly as chunk.Split does
	case err == io.ErrUnexpectedEOF:
		// The whole object arrived inside one frame, so its length is known now.
		return chunk.SplitEach(bytes.NewReader(head[:n]), DataFrameSize(n, chunkSize), fn)
	case err != nil:
		return err
	}
	return chunk.SplitEach(io.MultiReader(bytes.NewReader(head), r), chunkSize, fn)
}

// idBytes copies a chunk id out of its chunk. Keeping c.ID[:] instead keeps the whole
// ports.Chunk alive — its Data included — for as long as the manifest holds the id: the
// manifest's id lists pinned every staged chunk's ciphertext and parity, so a publish held
// 1.6× the file in memory even with Stage streaming (measured: 617 MB live staging a 512 MB
// file). TestStageHoldsOneStripeNotTheFile guards it.
func idBytes(id ports.ChunkID) []byte {
	b := make([]byte, len(id))
	copy(b, id[:])
	return b
}

// splitFile is splitFileEach collected: every frame of the object at once.
func splitFile(r io.Reader, chunkSize int) ([][]byte, error) {
	if chunkSize < chunk.MinChunkSize {
		return chunk.Split(r, chunkSize) // one place reports a bad chunk size
	}
	head := make([]byte, chunkSize-chunk.HeaderSize)
	n, err := io.ReadFull(r, head)
	switch {
	case err == io.EOF:
		return nil, nil // empty input yields zero frames, exactly as chunk.Split does
	case err == io.ErrUnexpectedEOF:
		// The whole object arrived inside one frame, so its length is known now.
		return chunk.Split(bytes.NewReader(head[:n]), DataFrameSize(n, chunkSize))
	case err != nil:
		return nil, err
	}
	// The object filled the first frame, so it is not a single short frame: hand the
	// bytes back to chunk.Split unchanged, prefix and all.
	return chunk.Split(io.MultiReader(bytes.NewReader(head), r), chunkSize)
}

// ManifestFrameSize is the frame size a sealed manifest blob of blobLen bytes is split
// at: the blob's own length plus the frame header when it fits in one chunk, else the
// data chunk size. Manifests carry no parity, so padding them to the data chunk size
// bought nothing — on the first production store 87.6 % of objects were 1.4 KB manifests
// padded to 65,536 B; at a 256 KiB default that store would have grown 3.9× for no
// content. chunk.Join accepts frames of any size ≥ chunk.MinChunkSize, so a true-length
// single frame round-trips unchanged.
func ManifestFrameSize(blobLen, chunkSize int) int {
	if fs := blobLen + chunk.HeaderSize; fs < chunkSize {
		return fs
	}
	return chunkSize
}

// LoadBlob fetches, verifies, and joins the sealed manifest blob
// referenced by a registry entry — still ciphertext.
func LoadBlob(ctx context.Context, store ports.ChunkStore, entry ports.Entry) ([]byte, error) {
	var mbuf bytes.Buffer
	l, err := ParseManifestLayout(entry)
	if err != nil {
		return nil, err
	}
	if l.Coded {
		frames, err := codedManifestFrames(ctx, store, l)
		if err != nil {
			return nil, err
		}
		if err := chunk.Join(&mbuf, frames); err != nil {
			return nil, fmt.Errorf("reassembling manifest: %w", err)
		}
		return mbuf.Bytes(), nil
	}
	mframes := make([][]byte, 0, len(entry.ManifestChunks))
	for _, id := range entry.ManifestChunks {
		c, err := store.Get(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("manifest chunk: %w", err)
		}
		if !c.Verify() {
			return nil, fmt.Errorf("manifest chunk %s: %w", id, ports.ErrCorrupt)
		}
		mframes = append(mframes, c.Data)
	}
	if err := chunk.Join(&mbuf, mframes); err != nil {
		return nil, fmt.Errorf("reassembling manifest: %w", err)
	}
	return mbuf.Bytes(), nil
}

// LoadFull opens the manifest with the full link: layout + secrets.
func LoadFull(ctx context.Context, store ports.ChunkStore, entry ports.Entry, h link.Handle) (*manifest.Manifest, error) {
	blob, err := LoadBlob(ctx, store, entry)
	if err != nil {
		return nil, err
	}
	return manifest.OpenFull(blob, h.LayoutKey(), h.ContentKey())
}

// LoadLayout opens only the outer layer with a care link: structure
// without secrets — the caretaker's whole world.
func LoadLayout(ctx context.Context, store ports.ChunkStore, entry ports.Entry, ch link.CareHandle) (*manifest.Layout, error) {
	blob, err := LoadBlob(ctx, store, entry)
	if err != nil {
		return nil, err
	}
	l, err := manifest.OpenLayout(blob, ch.LayoutKey)
	if err != nil {
		return nil, err
	}
	if l.Root() != ch.Root {
		return nil, fmt.Errorf("layout root %s does not match care link root %s", l.Root(), ch.Root)
	}
	return l, nil
}

// fetchDataRange returns the ciphertext data chunks first..last (inclusive), in order. It
// reads only those chunks while they are all present and hash-correct; a stripe that has
// lost one of them is read in full — its other data shards and its parity — and rebuilt,
// and every rebuilt chunk is checked against the hash the root commits before it is used.
// A range therefore costs the chunks it covers, plus one stripe's worth for each stripe
// that has to be repaired, never the whole file.
func fetchDataRange(ctx context.Context, store ports.ChunkStore, m *manifest.Manifest, first, last int) ([][]byte, error) {
	dataIDs := m.ChunkIDs()
	if first > last {
		return nil, nil
	}
	if first < 0 || last >= len(dataIDs) {
		return nil, fmt.Errorf("chunks %d..%d outside the file's %d", first, last, len(dataIDs))
	}
	get := func(id ports.ChunkID) ([]byte, bool) {
		c, err := store.Get(ctx, id)
		if err != nil || ports.HashBytes(c.Data) != id {
			return nil, false // lost or corrupt — to the decoder, corruption IS loss
		}
		return c.Data, true
	}
	out := make([][]byte, last-first+1)
	if m.K == 0 { // uncoded manifest: every chunk must be present
		for i := first; i <= last; i++ {
			d, ok := get(dataIDs[i])
			if !ok {
				return nil, fmt.Errorf("chunk %d: %w (no erasure coding to recover with)", i, ports.ErrNotFound)
			}
			out[i-first] = d
		}
		return out, nil
	}

	p := erasure.Params{K: m.K, N: m.N}
	parityIDs := m.ParityIDs()
	for j := first / p.K; j <= last/p.K; j++ {
		lo := j * p.K
		hi := min(lo+p.K, len(dataIDs))
		realData := hi - lo
		want0, want1 := max(lo, first), min(hi-1, last)

		shards := make([][]byte, p.N)
		missing := 0
		for i := want0; i <= want1; i++ {
			if d, ok := get(dataIDs[i]); ok {
				shards[i-lo] = d
			} else {
				missing++
			}
		}
		if missing > 0 {
			// Rebuild needs the stripe: the data shards the range did not cover, then parity.
			for i := 0; i < realData; i++ {
				if shards[i] == nil && (lo+i < want0 || lo+i > want1) {
					if d, ok := get(dataIDs[lo+i]); ok {
						shards[i] = d
					}
				}
			}
			for q := 0; q < p.ParityShards(); q++ {
				if d, ok := get(parityIDs[j*p.ParityShards()+q]); ok {
					shards[p.K+q] = d
				}
			}
			if err := erasure.ReconstructStripe(p, shards, realData); err != nil {
				return nil, fmt.Errorf("stripe %d: %d data shard(s) lost and %w", j, missing, err)
			}
			for i := want0; i <= want1; i++ {
				if ports.HashBytes(shards[i-lo]) != dataIDs[i] {
					return nil, fmt.Errorf("stripe %d: reconstructed chunk %d does not match its manifest hash", j, i)
				}
			}
		}
		for i := want0; i <= want1; i++ {
			out[i-first] = shards[i-lo]
		}
	}
	return out, nil
}

// ErrRangeNotSatisfiable is a byte range that starts past the end of the file.
var ErrRangeNotSatisfiable = errors.New("range not satisfiable")

// OpenManifest looks up h's entry and opens its manifest with the full link, refusing a
// manifest that is not the one h's root names. A ranged reader opens it once and reads
// many ranges against it.
func OpenManifest(ctx context.Context, store ports.ChunkStore, reg ports.Registry, h link.Handle) (*manifest.Manifest, error) {
	entry, ok, err := reg.Lookup(ctx, h.Root)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%s: %w", h.Root, ports.ErrNoSuchEntry)
	}
	m, err := LoadFull(ctx, store, entry, h)
	if err != nil {
		return nil, err
	}
	if m.Root() != h.Root {
		return nil, fmt.Errorf("manifest root %s does not match requested root %s", m.Root(), h.Root)
	}
	return m, nil
}

// RangeChunks returns the data chunks, first..last inclusive, that hold bytes [off, off+n)
// of m's file, with n clamped to the file's end; ok is false when the clamped range is
// empty. Every content frame but the last carries a full payload (chunk.Split), so byte o
// lives in frame o / (ChunkSize − HeaderSize); filler frames only ever follow the content.
func RangeChunks(m *manifest.Manifest, off, n int64) (first, last int, ok bool, err error) {
	if off < 0 || n < 0 {
		return 0, 0, false, fmt.Errorf("negative range %d+%d", off, n)
	}
	if off > m.FileSize || (off == m.FileSize && n > 0) {
		return 0, 0, false, fmt.Errorf("%w: offset %d, file is %d bytes", ErrRangeNotSatisfiable, off, m.FileSize)
	}
	end := min(off+n, m.FileSize)
	if end <= off {
		return 0, 0, false, nil
	}
	payload := m.ChunkSize - chunk.HeaderSize
	if payload <= 0 {
		return 0, 0, false, fmt.Errorf("manifest frame size %d holds no payload", m.ChunkSize)
	}
	return int(off / payload), int((end - 1) / payload), true, nil
}

// ReadRange writes bytes [off, off+n) of m's file to w, n clamped to the file's end. It
// fetches, and decrypts, only the chunks the range covers (fetchDataRange). Each chunk
// decrypts on its own — a convergent chunk with its own secret, a private one with the
// file key and its own index — so no other part of the file is needed.
func ReadRange(ctx context.Context, store ports.ChunkStore, m *manifest.Manifest, off, n int64, w io.Writer) error {
	first, last, ok, err := RangeChunks(m, off, n)
	if err != nil || !ok {
		return err
	}
	mode, err := crypto.ParseMode(m.Mode)
	if err != nil {
		return err
	}
	var fileKey [crypto.KeySize]byte
	if mode == crypto.Private {
		copy(fileKey[:], m.FileKey)
	}
	cts, err := fetchDataRange(ctx, store, m, first, last)
	if err != nil {
		return err
	}
	payload := m.ChunkSize - chunk.HeaderSize
	end := min(off+n, m.FileSize)
	for k, ct := range cts {
		i := first + k
		var pt []byte
		switch mode {
		case crypto.Convergent:
			var secret [crypto.SecretSize]byte
			copy(secret[:], m.ChunkSecrets[i])
			pt, err = crypto.ConvergentDecrypt(ct, secret)
		case crypto.Private:
			pt, err = crypto.PrivateDecrypt(fileKey, uint64(i), ct)
		}
		if err != nil {
			return fmt.Errorf("chunk %d: %w", i, err)
		}
		if len(pt) < chunk.HeaderSize {
			return fmt.Errorf("chunk %d: %w", i, chunk.ErrBadFrame)
		}
		have := int64(binary.BigEndian.Uint64(pt[:chunk.HeaderSize]))
		if have > int64(len(pt)-chunk.HeaderSize) {
			return fmt.Errorf("chunk %d: %w: claims %d payload bytes", i, chunk.ErrBadFrame, have)
		}
		base := int64(i) * payload // file offset of this frame's first payload byte
		lo, hi := max(off, base)-base, min(end, base+have)-base
		if hi < lo || (hi < min(end, base+payload)-base) {
			return fmt.Errorf("chunk %d: %w: holds %d bytes, the range needs %d", i, chunk.ErrBadFrame, have, min(end, base+payload)-base)
		}
		if _, err := w.Write(pt[chunk.HeaderSize+lo : chunk.HeaderSize+hi]); err != nil {
			return err
		}
	}
	return nil
}

func fileSizeOf(frames [][]byte) int64 {
	var total int64
	for _, f := range frames {
		total += int64(frameLen(f))
	}
	return total
}

func frameLen(f []byte) int {
	n := 0
	for i := 0; i < chunk.HeaderSize; i++ {
		n = n<<8 | int(f[i])
	}
	return n
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
