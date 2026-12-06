package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// breakColdRecord points height h's log offset at a different record, so a
// cold read of h comes back as the wrong block — the same outcome as a corrupt
// or unreadable record. It returns a function that restores it.
func breakColdRecord(t *testing.T, bc *Blockchain, h uint64) func() {
	t.Helper()
	bc.mu.Lock()
	defer bc.mu.Unlock()
	bc.cold.forgetFrom(0)
	bc.store.mu.Lock()
	orig := bc.store.offsets[h]
	bc.store.offsets[h] = bc.store.offsets[h+1]
	bc.store.mu.Unlock()
	return func() {
		bc.store.mu.Lock()
		bc.store.offsets[h] = orig
		bc.store.mu.Unlock()
	}
}

// Regression (ANALYSIS Tier 0 #4): a failed cold read used to come back as the
// header-only placeholder, which BlocksRange served to peers as an empty block,
// FindTxProof could report as Found, and Save exported as an unreplayable file.
func TestColdReadFailureIsAnErrorNotAPlaceholder(t *testing.T) {
	f := newOffloadFixture(t, 40)
	bc := f.bc
	offloadEvery(bc, 6)
	restore := breakColdRecord(t, bc, 12)

	// BlocksRange stops before the unreadable body instead of serving it empty.
	rng := bc.BlocksRange(5, 14, 100)
	if len(rng) != 7 {
		t.Fatalf("BlocksRange returned %d blocks, want the 7 before the failure", len(rng))
	}
	for _, b := range rng {
		if b.IsPlaceholder() {
			t.Fatalf("BlocksRange served a placeholder for block %d", b.Index)
		}
	}
	if _, err := bc.BlocksRangeErr(5, 14, 100); !errors.Is(err, ErrBodyUnavailable) {
		t.Fatalf("BlocksRangeErr: %v, want ErrBodyUnavailable", err)
	}

	pay := f.want[12].Transactions[1]
	if pr, ok := bc.FindTxProof(pay.Hash()); ok || pr.Found {
		t.Fatal("FindTxProof reported a transaction whose block cannot be read")
	}
	if _, err := bc.FindTxProofErr(pay.Hash()); !errors.Is(err, ErrBodyUnavailable) {
		t.Fatalf("FindTxProofErr: %v, want ErrBodyUnavailable", err)
	}
	if _, err := bc.FindTxProofErr("00"); !errors.Is(err, ErrTxNotFound) {
		t.Fatalf("FindTxProofErr on an unknown tx: %v, want ErrTxNotFound", err)
	}
	if _, err := bc.BlockBodyAt(12); !errors.Is(err, ErrBodyUnavailable) {
		t.Fatalf("BlockBodyAt: %v, want ErrBodyUnavailable", err)
	}
	if bc.OffloadStats().Errors == 0 {
		t.Fatal("failed cold reads were not counted")
	}

	out := filepath.Join(t.TempDir(), "export.json")
	if err := bc.Save(out); !errors.Is(err, ErrBodyUnavailable) {
		t.Fatalf("Save with an unreadable body: %v, want ErrBodyUnavailable", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("a failed Save left a file behind")
	}

	// Once the record reads again, everything works and the export replays.
	restore()
	if got := bc.BlocksRange(5, 14, 100); len(got) != 10 {
		t.Fatalf("after repair BlocksRange returned %d", len(got))
	}
	if pr, err := bc.FindTxProofErr(pay.Hash()); err != nil || !pr.Found ||
		!VerifyMerkleProof(pay.Hash(), pr.MerkleRoot, pr.Proof) {
		t.Fatalf("after repair FindTxProofErr: %v", err)
	}
	if err := bc.Save(out); err != nil {
		t.Fatalf("Save of an offloaded chain: %v", err)
	}
	back, err := Load(out)
	if err != nil {
		t.Fatalf("Load of the streamed export: %v", err)
	}
	if back.Tip().Hash != bc.Tip().Hash {
		t.Fatal("the exported chain does not replay to the same tip")
	}
}

// A pruned chain has no bodies to export, so Save refuses instead of writing
// placeholders Load would reject.
func TestSaveRefusesAPrunedChain(t *testing.T) {
	bc := NewBlockchain()
	chainOfHeight(t, bc, 20)
	cb := bc.Blocks()[3].Transactions[0].Hash()
	pruneEvery(bc, 5)
	out := filepath.Join(t.TempDir(), "pruned.json")
	if err := bc.Save(out); !errors.Is(err, ErrPrunedBody) {
		t.Fatalf("Save of a pruned chain: %v, want ErrPrunedBody", err)
	}
	// Pruning de-indexes the block, so the node cannot know the tx was there:
	// the miss says both "not found" and "bodies are pruned".
	if _, err := bc.FindTxProofErr(cb); !errors.Is(err, ErrPrunedBody) || !errors.Is(err, ErrTxNotFound) {
		t.Fatalf("FindTxProofErr in a pruned block: %v, want ErrTxNotFound+ErrPrunedBody", err)
	}
}
