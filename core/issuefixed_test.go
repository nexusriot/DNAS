package core

import (
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

func TestIssueFixedSealsAtBirth(t *testing.T) {
	withUpgradeAt(t, UpgradeAssetSupply, 0)
	withUpgradeAt(t, UpgradeAssetOps, 0)
	withUpgradeAt(t, UpgradeIssueFixed, 0)

	bc := NewBlockchain()
	issuer, _ := wallet.New()
	miner, _ := wallet.New()
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), nil))
	matureCoinbase(t, bc)

	issue := Transaction{From: issuer.Address(), Fee: testFee, Nonce: 0,
		Issue: &AssetIssue{Ticker: "GOLD", Supply: 100, Fixed: true}}
	if err := issue.Sign(issuer); err != nil {
		t.Fatal(err)
	}
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), []Transaction{issue}))
	id := IssuedAssetID(issuer.Address(), 0, issue.Issue)
	rec, ok := bc.state.Lookup(assetSupplyKey(id))
	if !ok || !rec.Fixed || rec.Supply != 100 {
		t.Fatalf("supply record %+v present=%v", rec, ok)
	}

	mint := Transaction{From: issuer.Address(), Fee: testFee, Nonce: 1, AssetID: id,
		AssetOp: &AssetOp{Op: AssetOpMint, Amount: 1, Ticker: "GOLD", IssueNonce: 0}}
	if err := mint.Sign(issuer); err != nil {
		t.Fatal(err)
	}
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), []Transaction{mint})); err == nil {
		t.Fatal("mint of a fixed issuance was accepted")
	}
}

func TestIssueFixedRejectedBeforeActivation(t *testing.T) {
	withoutUpgrade(t, UpgradeIssueFixed)
	bc := NewBlockchain()
	issuer, _ := wallet.New()
	miner, _ := wallet.New()
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), nil))
	matureCoinbase(t, bc)

	issue := Transaction{From: issuer.Address(), Fee: testFee, Nonce: 0,
		Issue: &AssetIssue{Ticker: "GOLD", Supply: 10, Fixed: true}}
	if err := issue.Sign(issuer); err != nil {
		t.Fatal(err)
	}
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), []Transaction{issue})); err == nil {
		t.Fatal("fixed issuance accepted before the upgrade")
	}
}

func TestIssueFixedChangesTxidOnlyWhenSet(t *testing.T) {
	plain := Transaction{From: "a", Issue: &AssetIssue{Ticker: "GOLD", Supply: 1}}
	fixed := plain
	fixed.Issue = &AssetIssue{Ticker: "GOLD", Supply: 1, Fixed: true}
	if plain.Hash() == fixed.Hash() {
		t.Fatal("fixed flag did not change the txid")
	}
	again := Transaction{From: "a", Issue: &AssetIssue{Ticker: "GOLD", Supply: 1}}
	if plain.Hash() != again.Hash() {
		t.Fatal("unset fixed flag changed the txid")
	}
}
