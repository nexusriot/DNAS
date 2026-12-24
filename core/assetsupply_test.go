package core

import (
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

func assetTransferTx(t *testing.T, from *wallet.Wallet, to, id string, amount, nonce uint64) Transaction {
	t.Helper()
	tx := Transaction{From: from.Address(), To: to, AssetID: id, Amount: amount, Fee: testFee, Nonce: nonce}
	if err := tx.Sign(from); err != nil {
		t.Fatal(err)
	}
	return tx
}

func sealTx(t *testing.T, w *wallet.Wallet, id string, nonce uint64) Transaction {
	t.Helper()
	return opTx(t, w, id, AssetOpSeal, 0, nonce)
}

// tryBlock mines a block with txs and reports AddBlock's verdict.
func tryBlock(t *testing.T, bc *Blockchain, miner string, txs ...Transaction) error {
	t.Helper()
	b, ok := buildBlockAt(bc, miner, txs, bc.Tip().Timestamp+1)
	if !ok {
		t.Fatal("mining aborted")
	}
	return bc.AddBlock(b)
}

// Regression (ANALYSIS Tier 1 #14): the mint cap is on the issuer's HOLDING,
// so mint-to-cap, transfer away, mint again inflates the total without bound.
// Below UpgradeAssetSupply that is still the rule; from it on the TOTAL is capped.
func TestAssetTotalSupplyIsCappedOnlyFromTheUpgrade(t *testing.T) {
	for _, active := range []bool{false, true} {
		name := "before"
		if active {
			name = "after"
		}
		t.Run(name, func(t *testing.T) {
			SetUpgradeHeight(UpgradeAssetOps, 0)
			if active {
				SetUpgradeHeight(UpgradeAssetSupply, 0)
			} else {
				ClearUpgradeHeight(UpgradeAssetSupply)
			}
			t.Cleanup(restoreUpgrades)

			bc, issuer, id := issuedChain(t)
			sink, _ := wallet.New()
			mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{opTx(t, issuer, id, AssetOpMint, MaxAssetSupply-1000, 1)}))
			mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{assetTransferTx(t, issuer, sink.Address(), id, MaxAssetSupply, 2)}))
			err := tryBlock(t, bc, issuer.Address(), opTx(t, issuer, id, AssetOpMint, 1000, 3))
			if !active && err != nil {
				t.Fatalf("pre-upgrade rule changed: the holding-capped mint was refused: %v", err)
			}
			if active {
				if err == nil || !strings.Contains(err.Error(), "TOTAL supply") {
					t.Fatalf("a mint past the total cap was accepted: %v", err)
				}
				rec, ok := bc.AssetSupply(id)
				if !ok || rec.Supply != MaxAssetSupply || rec.Issuer != issuer.Address() || rec.Fixed {
					t.Fatalf("supply record %+v ok=%v", rec, ok)
				}
			}
		})
	}
}

func TestSealFixesSupply(t *testing.T) {
	SetUpgradeHeight(UpgradeAssetOps, 0)
	SetUpgradeHeight(UpgradeAssetSupply, 0)
	t.Cleanup(restoreUpgrades)

	bc, issuer, id := issuedChain(t)
	if rec, ok := bc.AssetSupply(id); !ok || rec.Supply != 1000 || rec.Fixed {
		t.Fatalf("record after issuance: %+v ok=%v", rec, ok)
	}
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{opTx(t, issuer, id, AssetOpMint, 500, 1)}))
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{sealTx(t, issuer, id, 2)}))
	if rec, _ := bc.AssetSupply(id); rec.Supply != 1500 || !rec.Fixed {
		t.Fatalf("record after seal: %+v", rec)
	}
	if err := tryBlock(t, bc, issuer.Address(), opTx(t, issuer, id, AssetOpMint, 1, 3)); err == nil ||
		!strings.Contains(err.Error(), "fixed supply") {
		t.Fatalf("mint after seal: %v", err)
	}
	if err := tryBlock(t, bc, issuer.Address(), sealTx(t, issuer, id, 3)); err == nil {
		t.Fatal("sealing twice was accepted")
	}
	// Burning still works on a fixed asset and lowers the committed total.
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{opTx(t, issuer, id, AssetOpBurn, 200, 3)}))
	if rec, _ := bc.AssetSupply(id); rec.Supply != 1300 || !rec.Fixed {
		t.Fatalf("record after burn: %+v", rec)
	}
	if info, _ := bc.Asset(id); info.Supply != 1300 {
		t.Fatalf("registry supply %d disagrees with the committed total", info.Supply)
	}
}

func TestSealRefusedBeforeUpgradeAndForLegacyAssets(t *testing.T) {
	SetUpgradeHeight(UpgradeAssetOps, 0)
	ClearUpgradeHeight(UpgradeAssetSupply)
	t.Cleanup(restoreUpgrades)

	bc, issuer, id := issuedChain(t)
	if err := tryBlock(t, bc, issuer.Address(), sealTx(t, issuer, id, 1)); err == nil ||
		!strings.Contains(err.Error(), "not active") {
		t.Fatalf("seal before the upgrade: %v", err)
	}
	// Activate AFTER the issuance: the asset has no committed total.
	SetUpgradeHeight(UpgradeAssetSupply, bc.Height()+1)
	if _, ok := bc.AssetSupply(id); ok {
		t.Fatal("a pre-upgrade asset has a supply record")
	}
	if err := tryBlock(t, bc, issuer.Address(), sealTx(t, issuer, id, 1)); err == nil ||
		!strings.Contains(err.Error(), "no committed supply record") {
		t.Fatalf("seal of a legacy asset: %v", err)
	}
	// And it keeps the legacy holding-capped mint.
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{opTx(t, issuer, id, AssetOpMint, 5, 1)}))
}

func TestSealValidation(t *testing.T) {
	op := &AssetOp{Op: AssetOpSeal, Amount: 1, Ticker: "GOLD"}
	if err := op.Validate(); err == nil {
		t.Fatal("a seal with an amount validated")
	}
	op.Amount = 0
	if err := op.Validate(); err != nil {
		t.Fatalf("a plain seal: %v", err)
	}
	// A supply record's key can never be an address.
	w, _ := wallet.New()
	tx := Transaction{From: w.Address(), To: assetSupplyKey("tokabc"), Amount: DustThreshold, Fee: testFee}
	if err := tx.Sign(w); err != nil {
		t.Fatal(err)
	}
	if err := CheckTxSanity(tx); err == nil {
		t.Fatal("a payment to an asset supply record's key passed sanity")
	}
}

// The block template must not pick a mint the sealed record will refuse: a
// seal and a mint queued together yield the seal alone.
func TestSelectRespectsSeal(t *testing.T) {
	SetUpgradeHeight(UpgradeAssetOps, 0)
	SetUpgradeHeight(UpgradeAssetSupply, 0)
	t.Cleanup(restoreUpgrades)

	bc, issuer, id := issuedChain(t)
	seal, mint := sealTx(t, issuer, id, 1), opTx(t, issuer, id, AssetOpMint, 10, 2)
	// Admission refuses the mint outright once the seal is queued ahead of it;
	// selection must hold the same line for a pool that came to hold both.
	bound := NewMempoolWithPolicy(64, 0).UseAccounts(bc)
	if ok, err := bound.Add(seal); !ok || err != nil {
		t.Fatalf("add seal: ok=%v err=%v", ok, err)
	}
	if ok, _ := bound.Add(mint); ok {
		t.Fatal("admission took a mint queued behind a seal of the same asset")
	}
	mp := poolHolding(t, bc, seal, mint)
	sel := mp.Select(bc, 10)
	if len(sel) != 1 || sel[0].AssetOp.Op != AssetOpSeal {
		t.Fatalf("selected %d transactions; want the seal alone", len(sel))
	}
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), sel))
}
