package core

import (
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

// sponsoredBlock mines a block carrying one sponsored payment and returns it
// with the sponsor's address. The miner is a third party, so the sponsor
// appears in the block ONLY as the fee payer.
func sponsoredBlock(t *testing.T) (*Blockchain, Block, string) {
	t.Helper()
	bc := NewBlockchain()
	sponsor, _ := wallet.New()
	sender, _ := wallet.New()
	recipient, _ := wallet.New()
	miner, _ := wallet.New()
	mustAdd(t, bc, mineOn(t, bc, sponsor.Address(), nil))
	matureCoinbase(t, bc)
	fund := signedTx(t, sponsor, sender.Address(), 2*DustThreshold, testFee, 0)
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), []Transaction{fund}))
	tx := sponsoredTx(t, sender, sponsor, recipient.Address(), 2*DustThreshold, testFee, 0)
	blk := mineOn(t, bc, miner.Address(), []Transaction{tx})
	mustAdd(t, bc, blk)
	return bc, blk, sponsor.Address()
}

// Regression (ANALYSIS Tier 0 #3): the filter left the fee payer out, so a
// block that debited a sponsor told a light client the sponsor was provably
// absent from it. Below the activation height that remains the (consensus)
// behaviour; the test pins both sides.
func TestFilterOmitsFeePayerBeforeUpgrade(t *testing.T) {
	withUpgrade(t, UpgradeFeeSponsor)
	withoutUpgrade(t, UpgradeFilterFeePayer)
	bc, blk, sponsor := sponsoredBlock(t)
	if BuildBlockFilter(blk).Match(sponsor) {
		t.Skip("false positive on the sponsor's address; nothing to assert")
	}
	f, ok := bc.BlockFilterAt(blk.Index)
	if !ok || f.Match(sponsor) {
		t.Fatalf("pre-activation filter changed: ok=%v", ok)
	}
}

func TestFilterIncludesFeePayerAfterUpgrade(t *testing.T) {
	withUpgrade(t, UpgradeFeeSponsor)
	withUpgrade(t, UpgradeFilterFeePayer)
	bc, blk, sponsor := sponsoredBlock(t)
	f, ok := bc.BlockFilterAt(blk.Index)
	if !ok || !f.Match(sponsor) {
		t.Fatalf("the fee payer is not in the filter (ok=%v): a sponsor would be told the block is clear of it", ok)
	}
	if !BuildBlockFilter(blk).Match(sponsor) {
		t.Fatal("BuildBlockFilter disagrees with the chain's filter")
	}
}

// The filter feeds the committed filter root, so the upgrade must compose with
// UpgradeFilterCommit: blocks carrying sponsored payments mine and validate
// with both active, and the commitment covers the payer.
func TestFilterFeePayerComposesWithFilterCommit(t *testing.T) {
	withUpgrade(t, UpgradeFeeSponsor)
	withUpgrade(t, UpgradeFilterFeePayer)
	SetUpgradeHeight(UpgradeFilterCommit, 1)
	t.Cleanup(func() { restoreUpgrade(UpgradeFilterCommit) })
	bc, blk, sponsor := sponsoredBlock(t)
	if blk.FilterRoot == "" {
		t.Fatal("precondition: the block should carry a filter commitment")
	}
	f, ok := bc.BlockFilterAt(blk.Index)
	if !ok || !f.Match(sponsor) {
		t.Fatal("the committed filter does not cover the fee payer")
	}
	if err := CheckFilterBinding(f, blk.Header()); err != nil {
		t.Fatalf("filter binding: %v", err)
	}
}
