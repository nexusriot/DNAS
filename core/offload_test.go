package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

// offloadEvery sets the resident window directly, bypassing the MinPruneKeep
// floor EnableOffload enforces, for the same reason pruneEvery does: honouring
// the floor would mean mining 132+ blocks in every test to observe a rule that
// has nothing to do with hashing. The floor is checked once, separately.
func offloadEvery(bc *Blockchain, keep uint64) {
	bc.mu.Lock()
	bc.armOffloadLocked(keep)
	bc.offloadLocked()
	bc.mu.Unlock()
}

// offloadFixture mines a chain with real transactions onto a block log: a miner
// that pays `dest` once per block after its first coinbase matures. It returns
// the chain, its path, the full pre-offload blocks (the ground truth) and the
// transactions' ids by height.
type offloadFixture struct {
	bc    *Blockchain
	path  string
	want  []Block
	dest  string
	miner *wallet.Wallet
}

func newOffloadFixture(t *testing.T, blocks int) *offloadFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chain.db")
	bc, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bc.Close() })
	miner, _ := wallet.New()
	dest, _ := wallet.New()
	nonce := uint64(0)
	for i := 0; i < blocks; i++ {
		var txs []Transaction
		if i >= CoinbaseMaturity+1 {
			txs = []Transaction{signedTx(t, miner, dest.Address(), Coin/100, testFee, nonce)}
			nonce++
		}
		mustAdd(t, bc, mineOn(t, bc, miner.Address(), txs))
	}
	return &offloadFixture{bc: bc, path: path, want: bc.Blocks(), dest: dest.Address(), miner: miner}
}

func residentBodies(bc *Blockchain) int {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	n := 0
	for i := 1; i < len(bc.blocks); i++ {
		if !bc.blocks[i].IsPlaceholder() {
			n++
		}
	}
	return n
}

// The point of the whole feature: bodies below the window are not in memory,
// and everything that serves a body still gets the real one.
func TestOffloadKeepsBodiesServedFromTheLog(t *testing.T) {
	f := newOffloadFixture(t, 40)
	bc := f.bc
	offloadEvery(bc, 6)

	if got := residentBodies(bc); got > 7 {
		t.Fatalf("%d bodies resident with a window of 6", got)
	}
	if !bc.blocks[10].IsPlaceholder() {
		t.Fatal("a deep block still has its body in memory")
	}
	for h := range f.want {
		got, ok := bc.BlockAt(uint64(h))
		if !ok || got.Hash != f.want[h].Hash || len(got.Transactions) != len(f.want[h].Transactions) {
			t.Fatalf("BlockAt(%d) after offloading: ok=%v hash=%s txs=%d, want %s with %d",
				h, ok, got.Hash, len(got.Transactions), f.want[h].Hash, len(f.want[h].Transactions))
		}
		if h > 0 && MerkleRoot(got.Transactions) != got.MerkleRoot {
			t.Fatalf("block %d read back from the log does not match its merkle root", h)
		}
	}
	if !bc.HasBody(10) || bc.BodyHeight() != 1 {
		t.Fatalf("HasBody(10)=%v BodyHeight=%d, want true and 1: cold bodies exist in the log", bc.HasBody(10), bc.BodyHeight())
	}
	if _, err := bc.BlockBodyAt(10); err != nil {
		t.Fatalf("BlockBodyAt on a cold height: %v", err)
	}

	// A transaction in a cold block is found, and its inclusion proof verifies.
	cold := f.want[12]
	if len(cold.Transactions) < 2 {
		t.Fatal("fixture: block 12 carries no payment")
	}
	pay := cold.Transactions[1]
	tx, loc, ok := bc.FindTx(pay.Hash())
	if !ok || loc.Height != 12 || tx.Hash() != pay.Hash() {
		t.Fatalf("FindTx for a cold transaction: ok=%v loc=%+v", ok, loc)
	}
	pr, ok := bc.FindTxProof(pay.Hash())
	if !ok || !VerifyMerkleProof(pay.Hash(), pr.MerkleRoot, pr.Proof) {
		t.Fatalf("the inclusion proof for a cold transaction does not verify: ok=%v", ok)
	}

	// A filter is built from the real body, never from the placeholder — an empty
	// filter would be a (false) proof of absence.
	flt, ok := bc.BlockFilterAt(12)
	if !ok || flt.N != BuildBlockFilter(cold).N || flt.N == 0 {
		t.Fatalf("filter for a cold block: ok=%v n=%d, want %d", ok, flt.N, BuildBlockFilter(cold).N)
	}

	rng := bc.BlocksRange(5, 14, 100)
	if len(rng) != 10 {
		t.Fatalf("BlocksRange returned %d blocks, want 10", len(rng))
	}
	for i, b := range rng {
		if b.IsPlaceholder() || b.Hash != f.want[5+i].Hash {
			t.Fatalf("BlocksRange[%d] is a placeholder or the wrong block", i)
		}
	}

	st := bc.OffloadStats()
	if st.Keep != 6 || st.Reads == 0 || st.Hits == 0 || st.Errors != 0 {
		t.Fatalf("stats = %+v, want reads and hits counted and no errors", st)
	}

	// A snapshot needs undo history the window has dropped: refused, not wrong.
	if _, err := bc.SnapshotAtChecked(10); !errors.Is(err, ErrSnapshotTooOld) {
		t.Fatalf("snapshot below the window: %v, want ErrSnapshotTooOld", err)
	}
	tip := bc.Height()
	snap, err := bc.SnapshotAtChecked(tip - 2)
	if err != nil {
		t.Fatalf("snapshot inside the window: %v", err)
	}
	if err := VerifySnapshot(snap); err != nil {
		t.Fatalf("snapshot inside the window does not verify: %v", err)
	}

	// And the window keeps moving as the chain grows.
	before := bc.OffloadStats().ColdTo
	for i := 0; i < 5; i++ {
		mustAdd(t, bc, mineOn(t, bc, f.miner.Address(), nil))
	}
	if after := bc.OffloadStats().ColdTo; after != before+5 {
		t.Fatalf("cold boundary moved %d -> %d over 5 blocks, want +5", before, after)
	}
	if got := residentBodies(bc); got > 7 {
		t.Fatalf("%d bodies resident after growing", got)
	}
}

// Opening replays the log one block at a time, so the peak is the window, and
// the chain it builds is the one a plain open builds.
func TestOffloadedOpenStreamsAndMatchesAPlainOpen(t *testing.T) {
	f := newOffloadFixture(t, 40)
	want := f.want
	if err := f.bc.Close(); err != nil {
		t.Fatal(err)
	}

	plain, err := Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()

	off, err := openChain(f.path, nil, 6)
	if err != nil {
		t.Fatal(err)
	}
	defer off.Close()

	if off.OffloadKeep() != 6 {
		t.Fatalf("OffloadKeep = %d", off.OffloadKeep())
	}
	if got := residentBodies(off); got > 7 {
		t.Fatalf("%d bodies resident after a streaming open with a window of 6", got)
	}
	if off.Tip().Hash != plain.Tip().Hash || off.Work().Cmp(plain.Work()) != 0 {
		t.Fatal("the offloaded open reached a different tip or cumulative work")
	}
	if off.Tip().StateRoot != plain.Tip().StateRoot ||
		off.Account(f.dest).Balance != plain.Account(f.dest).Balance ||
		off.Account(f.miner.Address()).Balance != plain.Account(f.miner.Address()).Balance ||
		off.Account(f.miner.Address()).Nonce != plain.Account(f.miner.Address()).Nonce {
		t.Fatal("the offloaded open reached a different ledger")
	}
	for h := range want {
		got, _ := off.BlockAt(uint64(h))
		if got.Hash != want[h].Hash || len(got.Transactions) != len(want[h].Transactions) {
			t.Fatalf("block %d differs after an offloaded open", h)
		}
	}
	// Continuing to mine on it works and persists.
	mustAdd(t, off, mineOn(t, off, f.miner.Address(), nil))
	if err := off.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.Height() != uint64(len(want)) {
		t.Fatalf("height %d after reopening, want %d", again.Height(), len(want))
	}
}

// OpenWith applies the minimum window, like EnablePruning does.
func TestOffloadWindowIsRaisedToTheReorgFloor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chain.db")
	bc, err := OpenWith(path, OpenOptions{Offload: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Close()
	if bc.OffloadKeep() != MinPruneKeep {
		t.Fatalf("window = %d, want the floor %d", bc.OffloadKeep(), MinPruneKeep)
	}
	if k, err := bc.EnableOffload(2); err != nil || k != MinPruneKeep {
		t.Fatalf("EnableOffload(2) = %d, %v, want %d", k, err, MinPruneKeep)
	}
}

func TestOffloadNeedsAStoreAndExcludesPruning(t *testing.T) {
	if _, err := NewBlockchain().EnableOffload(MinPruneKeep); err == nil {
		t.Fatal("offloading with nowhere to read bodies back from was accepted")
	}

	path := filepath.Join(t.TempDir(), "chain.db")
	bc, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Close()
	pruneEvery(bc, MinPruneKeep)
	if _, err := bc.EnableOffload(MinPruneKeep); err == nil {
		t.Fatal("offloading was enabled on a pruning chain")
	}

	path2 := filepath.Join(t.TempDir(), "chain2.db")
	bc2, err := Open(path2)
	if err != nil {
		t.Fatal(err)
	}
	defer bc2.Close()
	if _, err := bc2.EnableOffload(MinPruneKeep); err != nil {
		t.Fatal(err)
	}
	if got := bc2.EnablePruning(MinPruneKeep); got != 0 || bc2.PruneKeep() != 0 {
		t.Fatalf("pruning was enabled on an offloading chain (returned %d)", got)
	}
}

// A reorg inside the window works against an offloaded chain and persists, and
// the bodies read back afterwards are the new branch's.
func TestOffloadSurvivesAReorgInsideTheWindow(t *testing.T) {
	f := newOffloadFixture(t, 30)
	bc := f.bc
	offloadEvery(bc, 12)
	tip := bc.Height()
	fork := tip - 3

	alt := NewBlockchain()
	for h := uint64(1); h <= fork; h++ {
		b, _ := bc.BlockAt(h)
		mustAdd(t, alt, b)
	}
	other, _ := wallet.New()
	var suffix []Block
	for i := 0; i < 5; i++ { // one longer than what it replaces
		b := mineOn(t, alt, other.Address(), nil)
		mustAdd(t, alt, b)
		suffix = append(suffix, b)
	}
	adopted, disconnected, err := bc.ReorgFrom(fork, suffix)
	if err != nil || !adopted || len(disconnected) != 3 {
		t.Fatalf("reorg: adopted=%v disconnected=%d err=%v", adopted, len(disconnected), err)
	}
	if bc.Tip().Hash != suffix[len(suffix)-1].Hash {
		t.Fatal("the reorg did not move the tip")
	}
	for h := uint64(0); h <= bc.Height(); h++ {
		got, ok := bc.BlockAt(h)
		if !ok || got.IsPlaceholder() && h > 0 {
			t.Fatalf("height %d unreadable after the reorg", h)
		}
	}
	if err := bc.Close(); err != nil {
		t.Fatal(err)
	}
	re, err := openChain(f.path, nil, 12)
	if err != nil {
		t.Fatalf("reopen after a reorg: %v", err)
	}
	defer re.Close()
	if re.Tip().Hash != suffix[len(suffix)-1].Hash {
		t.Fatal("the reorg was not persisted")
	}
}

// The address index is rebuilt from bodies, and most of them are cold.
func TestOffloadedAddressIndexSeesColdBlocks(t *testing.T) {
	f := newOffloadFixture(t, 40)
	f.bc.EnableAddressIndex()
	wantN, ok := f.bc.AddressHistoryLen(f.dest)
	if !ok || wantN == 0 {
		t.Fatalf("fixture: the plain index holds %d entries for the payee (on=%v)", wantN, ok)
	}
	if err := f.bc.Close(); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(f.path + ".addridx") // force a rebuild from the blocks

	off, err := openChain(f.path, nil, 6)
	if err != nil {
		t.Fatal(err)
	}
	defer off.Close()
	off.EnableAddressIndex()
	if n, _ := off.AddressHistoryLen(f.dest); n != wantN {
		t.Fatalf("index over an offloaded chain has %d entries for the payee, want %d", n, wantN)
	}
	entries, ok := off.AddressHistory(f.dest, 0, 1000)
	if !ok || len(entries) != wantN {
		t.Fatalf("AddressHistory returned %d entries (ok=%v), want %d", len(entries), ok, wantN)
	}
	for _, e := range entries {
		if e.Tx.Hash() != e.Hash {
			t.Fatal("an address-history entry resolved against the wrong body")
		}
	}
}

// A store that is header-only below a snapshot cannot be streamed; it opens the
// usual way and the window is armed over it.
func TestOffloadOpensAPrunedStore(t *testing.T) {
	f := newOffloadFixture(t, 30)
	pruneEvery(f.bc, 6)
	if err := f.bc.CompactStore(); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if err := f.bc.Close(); err != nil {
		t.Fatal(err)
	}
	off, err := openChain(f.path, nil, 6)
	if err != nil {
		t.Fatalf("offload over a pruned store: %v", err)
	}
	defer off.Close()
	if off.BodyHeight() <= 1 {
		t.Fatalf("BodyHeight = %d: a pruned prefix has no body to read back", off.BodyHeight())
	}
	if _, err := off.BlockBodyAt(1); !errors.Is(err, ErrPrunedBody) {
		t.Fatalf("a genuinely pruned body: %v, want ErrPrunedBody", err)
	}
	if st := off.OffloadStats(); st.Errors != 0 {
		t.Fatalf("reading a pruned height counted as a cold-read error: %+v", st)
	}
	if _, ok := off.BlockAt(off.Height()); !ok {
		t.Fatal("the tip is unreadable")
	}
}

// A fast-synced chain written to a store reopens as the same chain: same tip,
// same ledger, header-only below the snapshot, bodies above it, and it keeps
// extending and persisting.
func TestCreateFromSnapshotPersistsAReopenableStore(t *testing.T) {
	src := newOffloadFixture(t, 40)
	tip := src.bc.Height()
	h := tip - 6
	snap, ok := src.bc.SnapshotAt(h)
	if !ok {
		t.Fatal("no snapshot")
	}
	var headers []Header
	for i := uint64(0); i <= h; i++ {
		b, _ := src.bc.BlockAt(i)
		headers = append(headers, b.Header())
	}
	var recent []Block
	for i := SnapshotBodiesFrom(h); i <= h; i++ {
		b, _ := src.bc.BlockAt(i)
		recent = append(recent, b)
	}

	path := filepath.Join(t.TempDir(), "fast", "chain.db")
	bc, err := CreateFromSnapshot(path, snap, headers, recent)
	if err != nil {
		t.Fatal(err)
	}
	for i := h + 1; i <= tip; i++ {
		b, _ := src.bc.BlockAt(i)
		if err := bc.AddBlock(b); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}
	if bc.Tip().Hash != src.bc.Tip().Hash || bc.Work().Cmp(src.bc.Work()) != 0 {
		t.Fatal("the fast-synced chain did not reach the source's tip and work")
	}
	if err := bc.Close(); err != nil {
		t.Fatal(err)
	}

	// Cold start from the store alone.
	re, err := Open(path)
	if err != nil {
		t.Fatalf("reopen a persisted fast-sync: %v", err)
	}
	defer re.Close()
	if re.Tip().Hash != src.bc.Tip().Hash || re.Tip().StateRoot != src.bc.Tip().StateRoot {
		t.Fatal("the reopened chain is not the one that was written")
	}
	for _, a := range []string{src.dest, src.miner.Address()} {
		if re.Account(a).Balance != src.bc.Account(a).Balance {
			t.Fatalf("balance of %s differs after the reopen", a)
		}
	}
	if re.BodyHeight() <= 1 {
		t.Fatalf("BodyHeight = %d, want the start of the bodies the store kept", re.BodyHeight())
	}
	if _, err := re.BlockBodyAt(1); !errors.Is(err, ErrPrunedBody) {
		t.Fatalf("a height below the snapshot: %v, want ErrPrunedBody", err)
	}
	if b, err := re.BlockBodyAt(tip); err != nil || b.Hash != src.bc.Tip().Hash {
		t.Fatalf("the tip body was not persisted: %v", err)
	}
	// And it extends on top, still persisting.
	mustAdd(t, re, mineOn(t, re, src.miner.Address(), nil))
	if re.Height() != tip+1 {
		t.Fatalf("height %d after extending", re.Height())
	}

	// A second run into the same path is refused, not merged.
	if _, err := CreateFromSnapshot(path, snap, headers, recent); err == nil {
		t.Fatal("a snapshot was installed over an existing chain")
	}
	// A seed without the bodies a reopen needs is refused.
	if _, err := CreateFromSnapshot(filepath.Join(t.TempDir(), "x.db"), snap, headers, nil); err == nil {
		t.Fatal("a placeholder-only seed was persisted")
	}
}
