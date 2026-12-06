package core

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

// forgedSnapshot builds a snapshot on a header chain mined at the EASIEST
// target the format allows: every header links and meets its own stated
// target, and the snapshot's state root is exactly what it claims — so only
// the difficulty rule can tell it from a real one.
func forgedSnapshot(t *testing.T) (Snapshot, []Header) {
	t.Helper()
	forger, _ := wallet.New()
	accounts := map[string]Account{forger.Address(): {Balance: 1_000_000 * Coin}}
	root := stateRoot(memStateOf(accounts))
	genesis := GenesisBlock().Header()
	headers := []Header{genesis}
	prev := genesis
	for i := 1; i <= 8; i++ {
		b := Block{Index: uint64(i), Timestamp: prev.Timestamp + TargetBlockTime, PrevHash: prev.Hash,
			MerkleRoot: "00", StateRoot: root, Bits: PowLimitBits}
		mined, ok := Mine(b, nil)
		if !ok {
			t.Fatal("mining aborted")
		}
		headers = append(headers, mined.Header())
		prev = mined.Header()
	}
	return Snapshot{Height: prev.Index, Header: prev, Accounts: accounts}, headers
}

// Regression (ANALYSIS Tier 1 #16): only the CLI caller checked the header
// chain's difficulty, so a library caller of NewFromSnapshotWithBodies or
// CreateFromSnapshot accepted a snapshot on a chain forged at PowLimit.
func TestSnapshotBootstrapChecksHeaderDifficulty(t *testing.T) {
	s, headers := forgedSnapshot(t)
	if err := VerifySnapshot(s); err != nil {
		t.Fatalf("precondition: the forged snapshot verifies on its own: %v", err)
	}
	if err := ValidateHeaderChain(headers[1:], headers[0].Hash, 0); err != nil {
		t.Fatalf("precondition: the forged chain passes the self-declared-work check: %v", err)
	}
	if _, err := NewFromSnapshot(s, headers); err == nil || !strings.Contains(err.Error(), "difficulty") {
		t.Fatalf("NewFromSnapshot on a forged-easy chain: %v, want a difficulty refusal", err)
	}
	path := filepath.Join(t.TempDir(), "fast.db")
	if _, err := CreateFromSnapshot(path, s, headers, nil); err == nil || !strings.Contains(err.Error(), "difficulty") {
		t.Fatalf("CreateFromSnapshot on a forged-easy chain: %v, want a difficulty refusal", err)
	}
}
