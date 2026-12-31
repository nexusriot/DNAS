package core

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

func csvHTLC(t *testing.T, delay uint64) (bc *Blockchain, alice, bob *wallet.Wallet, preimage []byte, script *HTLCScript, addr string) {
	t.Helper()
	bc = NewBlockchain()
	alice, _ = wallet.New()
	bob, _ = wallet.New()
	preimage = []byte("relative-lock-preimage")
	sum := sha256.Sum256(preimage)
	hash := hex.EncodeToString(sum[:])
	var err error
	addr, err = wallet.HTLCDelayAddress(hash, alice.PublicKeyHex(), bob.PublicKeyHex(), delay)
	if err != nil {
		t.Fatal(err)
	}
	script = &HTLCScript{Hash: MustHex(hash), Recipient: alice.PublicKey(), Sender: bob.PublicKey(), Delay: delay}
	if err := bc.AddBlock(mineOn(t, bc, addr, nil)); err != nil {
		t.Fatal(err)
	}
	matureCoinbase(t, bc)
	return
}

func TestCSVRecordsCreditHeight(t *testing.T) {
	withUpgradeAt(t, UpgradeCSV, 0)
	miner, _ := wallet.New()
	bc := NewBlockchain()
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), nil)); err != nil {
		t.Fatal(err)
	}
	if got := bc.Account(miner.Address()).CreditHeight; got != 1 {
		t.Fatalf("credit height %d, want 1", got)
	}
}

func TestCSVLeavesCreditHeightUnsetBeforeActivation(t *testing.T) {
	withoutUpgrade(t, UpgradeCSV)
	miner, _ := wallet.New()
	bc := NewBlockchain()
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), nil)); err != nil {
		t.Fatal(err)
	}
	if got := bc.Account(miner.Address()).CreditHeight; got != 0 {
		t.Fatalf("credit height %d before csv, want 0", got)
	}
}

func TestRelativeHTLCRefundRespectsDelay(t *testing.T) {
	withUpgradeAt(t, UpgradeCSV, 0)
	delay := uint64(CoinbaseMaturity + 2)
	bc, _, bob, _, script, addr := csvHTLC(t, delay)
	miner, _ := wallet.New()

	if got := bc.Account(addr).CreditHeight; got != 1 {
		t.Fatalf("funded credit height %d, want 1", got)
	}
	open := uint64(1) + delay
	if bc.Height()+1 >= open {
		t.Fatalf("test setup: next height %d already >= open %d", bc.Height()+1, open)
	}

	early := Transaction{From: addr, To: bob.Address(), Amount: 5 * Coin, Fee: Coin, Nonce: 0, HTLC: script}
	early.SignHTLCRefund(bob)
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), []Transaction{early})); err == nil {
		t.Fatal("relative refund before the delay must be rejected")
	}

	for bc.Height()+1 < open {
		if err := bc.AddBlock(mineOn(t, bc, miner.Address(), nil)); err != nil {
			t.Fatal(err)
		}
	}
	refund := Transaction{From: addr, To: bob.Address(), Amount: 5 * Coin, Fee: Coin, Nonce: 0, HTLC: script}
	refund.SignHTLCRefund(bob)
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), []Transaction{refund})); err != nil {
		t.Fatalf("refund after the relative delay should be accepted: %v", err)
	}
	if bc.Balance(bob.Address()) != 5*Coin {
		t.Fatalf("bob = %d, want %d", bc.Balance(bob.Address()), 5*Coin)
	}
}

func TestRelativeHTLCRejectedBeforeCSV(t *testing.T) {
	withoutUpgrade(t, UpgradeCSV)
	delay := uint64(5)
	bc, _, bob, _, script, addr := csvHTLC(t, delay)
	miner, _ := wallet.New()
	refund := Transaction{From: addr, To: bob.Address(), Amount: 5 * Coin, Fee: Coin, Nonce: 0, HTLC: script}
	refund.SignHTLCRefund(bob)
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), []Transaction{refund})); err == nil {
		t.Fatal("a relative htlc spend was accepted before csv activated")
	}
}

func TestAbsoluteHTLCStillWorksWithCSV(t *testing.T) {
	withUpgradeAt(t, UpgradeCSV, 0)
	timeout := uint64(1 + CoinbaseMaturity + 2)
	bc, _, bob, _, script, addr := htlcFixture(t, timeout)
	miner, _ := wallet.New()
	for bc.Height()+1 < timeout {
		if err := bc.AddBlock(mineOn(t, bc, miner.Address(), nil)); err != nil {
			t.Fatal(err)
		}
	}
	refund := Transaction{From: addr, To: bob.Address(), Amount: 5 * Coin, Fee: Coin, Nonce: 0, HTLC: script}
	refund.SignHTLCRefund(bob)
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), []Transaction{refund})); err != nil {
		t.Fatalf("absolute refund after csv: %v", err)
	}
}

func TestHTLCDelayDoesNotChangeAbsoluteTxid(t *testing.T) {
	alice, _ := wallet.New()
	bob, _ := wallet.New()
	hash := sha256.Sum256([]byte("x"))
	addr, err := wallet.HTLCAddress(hex.EncodeToString(hash[:]), alice.PublicKeyHex(), bob.PublicKeyHex(), 40)
	if err != nil {
		t.Fatal(err)
	}
	plain := Transaction{From: addr, To: bob.Address(), Amount: Coin, Fee: testFee, Nonce: 0,
		HTLC: &HTLCScript{Hash: hash[:], Recipient: alice.PublicKey(), Sender: bob.PublicKey(), Timeout: 40}}
	withDelayZero := plain
	withDelayZero.HTLC = &HTLCScript{Hash: hash[:], Recipient: alice.PublicKey(), Sender: bob.PublicKey(), Timeout: 40, Delay: 0}
	if plain.Hash() != withDelayZero.Hash() {
		t.Fatal("a zero delay changed an absolute htlc txid")
	}
	relAddr, err := wallet.HTLCDelayAddress(hex.EncodeToString(hash[:]), alice.PublicKeyHex(), bob.PublicKeyHex(), 40)
	if err != nil {
		t.Fatal(err)
	}
	if relAddr == addr {
		t.Fatal("a relative contract reused the absolute address")
	}
}

func TestCreditHeightSurvivesATopUpAndClearsWhenEmpty(t *testing.T) {
	withUpgradeAt(t, UpgradeCSV, 0)
	funder, _ := wallet.New()
	dest, _ := wallet.New()
	bc := NewBlockchain()
	for i := 0; i < 3; i++ {
		mustAdd(t, bc, mineOn(t, bc, funder.Address(), nil))
	}
	matureCoinbase(t, bc)
	mustAdd(t, bc, mineOn(t, bc, funder.Address(),
		[]Transaction{signedTx(t, funder, dest.Address(), 5*Coin, testFee, 0)}))
	first := bc.Account(dest.Address()).CreditHeight
	if first == 0 {
		t.Fatal("first funding did not record a credit height")
	}
	mustAdd(t, bc, mineOn(t, bc, funder.Address(),
		[]Transaction{signedTx(t, funder, dest.Address(), Coin, testFee, 1)}))
	if got := bc.Account(dest.Address()).CreditHeight; got != first {
		t.Fatalf("a top-up moved the credit height from %d to %d", first, got)
	}
	bal := bc.Balance(dest.Address())
	mustAdd(t, bc, mineOn(t, bc, funder.Address(),
		[]Transaction{signedTx(t, dest, funder.Address(), bal-testFee, testFee, 0)}))
	if got := bc.Account(dest.Address()); got.Balance != 0 || got.CreditHeight != 0 {
		t.Fatalf("empty account kept credit height %d (balance %d)", got.CreditHeight, got.Balance)
	}
}

func TestRelativeRefundStaysOutOfTheTemplateUntilOpen(t *testing.T) {
	withUpgradeAt(t, UpgradeCSV, 0)
	delay := uint64(CoinbaseMaturity + 2)
	bc, _, bob, _, script, addr := csvHTLC(t, delay)
	mp := NewMempoolWithPolicy(64, 0).UseAccounts(bc)
	refund := Transaction{From: addr, To: bob.Address(), Amount: 5 * Coin, Fee: Coin, Nonce: 0, HTLC: script}
	refund.SignHTLCRefund(bob)
	if ok, err := mp.Add(refund); !ok || err != nil {
		t.Fatalf("early relative refund should queue: ok=%v err=%v", ok, err)
	}
	if got := mp.Select(bc, 10); len(got) != 0 {
		t.Fatalf("selected a relative refund before its delay: %d txs", len(got))
	}
	miner, _ := wallet.New()
	open := uint64(1) + delay
	for bc.Height()+1 < open {
		mustAdd(t, bc, mineOn(t, bc, miner.Address(), nil))
	}
	if got := mp.Select(bc, 10); len(got) != 1 {
		t.Fatalf("relative refund not selected after the delay: %d txs", len(got))
	}
}

func TestScriptSequenceLockEnforcedByConsensus(t *testing.T) {
	withUpgradeAt(t, UpgradeScript, 0)
	withUpgradeAt(t, UpgradeCSV, 0)
	funder, _ := wallet.New()
	alice, _ := wallet.New()
	bc := NewBlockchain()
	for i := 0; i < 3; i++ {
		mustAdd(t, bc, mineOn(t, bc, funder.Address(), nil))
	}
	matureCoinbase(t, bc)

	delay := uint64(3)
	script, err := ScriptSequenceLock(pubHex(alice), delay)
	if err != nil {
		t.Fatal(err)
	}
	scriptAddr, _ := ScriptAddress(script)
	mustAdd(t, bc, mineOn(t, bc, funder.Address(),
		[]Transaction{signedTx(t, funder, scriptAddr, 20*Coin, testFee, 0)}))
	credit := bc.Account(scriptAddr).CreditHeight
	if credit == 0 {
		t.Fatal("script account has no credit height")
	}

	spend := Transaction{From: scriptAddr, To: funder.Address(), Amount: Coin,
		Fee: testFee, Nonce: 0, Script: &ScriptAuth{Script: MustHex(script)}}
	spend.Script.Args = []HexBytes{signFor(t, alice, spend)}
	seq, err := spend.ScriptSequence()
	if err != nil {
		t.Fatal(err)
	}
	if seq != delay {
		t.Fatalf("script sequence %d, want %d", seq, delay)
	}
	if err := bc.AddBlock(mineOn(t, bc, funder.Address(), []Transaction{spend})); err == nil {
		t.Fatal("a sequence-locked spend was accepted before the delay")
	}
	for bc.Height()+1 < credit+delay {
		mustAdd(t, bc, mineOn(t, bc, funder.Address(), nil))
	}
	mustAdd(t, bc, mineOn(t, bc, funder.Address(), []Transaction{spend}))
	if got := bc.Balance(funder.Address()); got < Coin {
		t.Fatalf("sequence-locked spend did not pay out")
	}
}

func TestCSVKnownUpgrade(t *testing.T) {
	if !KnownUpgrade(UpgradeCSV) {
		t.Fatal("csv is not in knownUpgrades, so -upgrades would reject its name")
	}
}
