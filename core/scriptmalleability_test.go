package core

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

// upperWitness rewrites the predicate and every witness item of tx to UPPER
// CASE inside the JSON text it appears in, which is what a relay that wanted to
// mint a second txid would do on the wire. It fails the test if the rewrite
// changed nothing (a witness with no a-f digit would make the check vacuous).
func upperWitness(t *testing.T, text string, tx Transaction) string {
	t.Helper()
	out := text
	items := append([]HexBytes{tx.Script.Script}, tx.Script.Args...)
	for _, it := range items {
		lower := it.String()
		if lower == "" {
			continue
		}
		out = strings.ReplaceAll(out, `"`+lower+`"`, `"`+strings.ToUpper(lower)+`"`)
	}
	if out == text {
		t.Fatal("precondition: upper-casing the witness changed nothing")
	}
	return out
}

// Flipping the case of a witness item used to leave a script spend valid while
// changing its txid. A transaction now holds those fields as bytes, so the same
// text in another case decodes to the same transaction: it verifies, has the
// same txid, and re-encodes as lowercase. A relay cannot mint a second id.
func TestCaseFlippedScriptWitnessIsTheSameTransaction(t *testing.T) {
	alice, _ := wallet.New()
	script, err := ScriptPayToPubKey(pubHex(alice))
	if err != nil {
		t.Fatal(err)
	}
	tx := scriptSpend(t, script, "dnasto", Coin, testFee, 0)
	tx.Script.Args = []HexBytes{signFor(t, alice, tx)}
	if err := tx.VerifySignature(); err != nil {
		t.Fatalf("a wallet-built spend was refused: %v", err)
	}

	raw, err := json.Marshal(tx)
	if err != nil {
		t.Fatal(err)
	}
	upper := upperWitness(t, string(raw), tx)

	var flipped Transaction
	if err := json.Unmarshal([]byte(upper), &flipped); err != nil {
		t.Fatalf("upper-case witness hex was rejected: %v", err)
	}
	if err := flipped.VerifySignature(); err != nil {
		t.Fatalf("the case-flipped witness should still verify: %v", err)
	}
	if flipped.Hash() != tx.Hash() {
		t.Fatal("case-flipping the witness minted a second txid")
	}
	again, err := json.Marshal(flipped)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(raw) {
		t.Fatalf("the flipped copy did not re-marshal to the lowercase form:\n got %s\nwant %s", again, raw)
	}

	// The mempool sees one transaction, not two.
	mp := NewMempool()
	if added, err := mp.Add(tx); err != nil || !added {
		t.Fatalf("mempool Add of the original: added=%v err=%v", added, err)
	}
	if added, err := mp.Add(flipped); err != nil || added {
		t.Fatalf("the case-flipped copy: added=%v err=%v, want a duplicate (false, nil)", added, err)
	}
	if mp.Size() != 1 {
		t.Fatalf("mempool holds %d transactions, want 1", mp.Size())
	}
}

// fundedScriptChain builds a chain whose script address (pay-to-alice) holds
// coin, and returns the chain, the script, its address and alice.
func fundedScriptChain(t *testing.T) (*Blockchain, string, string, *wallet.Wallet, *wallet.Wallet) {
	t.Helper()
	funder, _ := wallet.New()
	alice, _ := wallet.New()
	bc := NewBlockchain()
	for i := 0; i < 3; i++ {
		mustAdd(t, bc, mineOn(t, bc, funder.Address(), nil))
	}
	matureCoinbase(t, bc)
	script, err := ScriptPayToPubKey(pubHex(alice))
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := ScriptAddress(script)
	mustAdd(t, bc, mineOn(t, bc, funder.Address(),
		[]Transaction{signedTx(t, funder, addr, 20*Coin, testFee, 0)}))
	return bc, script, addr, alice, funder
}

// A block carrying the case-flipped copy of a script spend is the same block:
// same merkle root, same hash, accepted — whether or not canonicalwitness is
// scheduled, since that upgrade is now a no-op and the type enforces the rule
// at every height.
func TestCaseFlippedScriptWitnessBlockIsIdenticalAtEverySchedule(t *testing.T) {
	withUpgradeAt(t, UpgradeScript, 0)
	dest, _ := wallet.New()
	spendFor := func(script, addr string, alice *wallet.Wallet) Transaction {
		tx := Transaction{From: addr, To: dest.Address(), Amount: Coin,
			Fee: testFee, Nonce: 0, Script: &ScriptAuth{Script: MustHex(script)}}
		tx.Script.Args = []HexBytes{signFor(t, alice, tx)}
		return tx
	}
	check := func(t *testing.T, bc *Blockchain, script, addr string, alice *wallet.Wallet, funder *wallet.Wallet) {
		tx := spendFor(script, addr, alice)
		blk := mineOn(t, bc, funder.Address(), []Transaction{tx})
		raw, err := json.Marshal(blk)
		if err != nil {
			t.Fatal(err)
		}
		var flipped Block
		if err := json.Unmarshal([]byte(upperWitness(t, string(raw), tx)), &flipped); err != nil {
			t.Fatalf("a block with upper-case witness hex was rejected on decode: %v", err)
		}
		if flipped.Hash != blk.Hash || flipped.MerkleRoot != blk.MerkleRoot {
			t.Fatal("the case-flipped block names a different hash or merkle root")
		}
		if got := MerkleRoot(flipped.Transactions); got != blk.MerkleRoot {
			t.Fatalf("merkle root of the flipped transactions = %s, want %s", got, blk.MerkleRoot)
		}
		if flipped.Transactions[len(flipped.Transactions)-1].Hash() != tx.Hash() {
			t.Fatal("the flipped transaction has a different txid")
		}
		if err := bc.AddBlock(flipped); err != nil {
			t.Fatalf("the case-flipped block was refused: %v", err)
		}
	}

	t.Run("unscheduled", func(t *testing.T) {
		withoutUpgrade(t, UpgradeCanonicalWitness)
		bc, script, addr, alice, funder := fundedScriptChain(t)
		check(t, bc, script, addr, alice, funder)
	})
	t.Run("scheduled", func(t *testing.T) {
		bc, script, addr, alice, funder := fundedScriptChain(t)
		withUpgradeAt(t, UpgradeCanonicalWitness, bc.Height()+1)
		check(t, bc, script, addr, alice, funder)
	})
}

func TestCanonicalWitnessIsAKnownUpgrade(t *testing.T) {
	if !KnownUpgrade(UpgradeCanonicalWitness) {
		t.Fatal("canonicalwitness cannot be scheduled with -upgrades")
	}
}
