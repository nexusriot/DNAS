package core

import (
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

func TestConfidentialShieldTransferUnshield(t *testing.T) {
	withUpgradeAt(t, UpgradeConfidential, 0)
	bc := NewBlockchain()
	alice, _ := wallet.New()
	bob, _ := wallet.New()
	miner, _ := wallet.New()
	mustAdd(t, bc, mineOn(t, bc, alice.Address(), nil))
	matureCoinbase(t, bc)

	blind, err := wallet.NewBlind()
	if err != nil {
		t.Fatal(err)
	}
	shieldAmt := uint64(5_000_000)
	open := wallet.Opening{Value: shieldAmt, Blind: blind}
	commit, err := wallet.Commit(open)
	if err != nil {
		t.Fatal(err)
	}
	rangeProof, err := wallet.ProveRange(open)
	if err != nil {
		t.Fatal(err)
	}
	openProof, err := wallet.ProveOpen(open)
	if err != nil {
		t.Fatal(err)
	}
	shield := Transaction{From: alice.Address(), Amount: shieldAmt, Fee: testFee, Nonce: 0,
		Confidential: &ConfidentialOp{Kind: ConfShield, Commit: commit, Proof: append(append([]byte{}, rangeProof...), openProof...)}}
	if err := shield.Sign(alice); err != nil {
		t.Fatal(err)
	}
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), []Transaction{shield}))
	if got := bc.Account(alice.Address()); len(got.ConfCommit) != 32 {
		t.Fatal("shield did not record a commitment")
	}
	if got := bc.Account(confPoolKey).Balance; got != shieldAmt {
		t.Fatalf("pool = %d, want %d", got, shieldAmt)
	}
	if !bc.Supply().Consistent {
		t.Fatal("supply inconsistent after shield")
	}

	payBlind, err := wallet.NewBlind()
	if err != nil {
		t.Fatal(err)
	}
	payAmt := uint64(2_000_000)
	pay := wallet.Opening{Value: payAmt, Blind: payBlind}
	payCommit, err := wallet.Commit(pay)
	if err != nil {
		t.Fatal(err)
	}
	change := wallet.Opening{Value: shieldAmt - payAmt, Blind: wallet.SubBlind(blind, payBlind)}
	changeCommit, err := wallet.Commit(change)
	if err != nil {
		t.Fatal(err)
	}
	payRange, err := wallet.ProveRange(pay)
	if err != nil {
		t.Fatal(err)
	}
	changeRange, err := wallet.ProveRange(change)
	if err != nil {
		t.Fatal(err)
	}
	xfer := Transaction{From: alice.Address(), To: bob.Address(), Fee: testFee, Nonce: 1,
		Confidential: &ConfidentialOp{
			Kind: ConfTransfer, Commit: payCommit, Change: changeCommit,
			Proof: append(append([]byte{}, payRange...), changeRange...), ToPub: bob.PublicKey(),
		}}
	if err := xfer.Sign(alice); err != nil {
		t.Fatal(err)
	}
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), []Transaction{xfer}))
	if len(bc.Account(bob.Address()).ConfCommit) != 32 {
		t.Fatal("bob has no confidential commitment")
	}

	// Bob needs public coin to pay the unshield fee.
	fund := Transaction{From: alice.Address(), To: bob.Address(), Amount: 10 * testFee, Fee: testFee, Nonce: 2}
	if err := fund.Sign(alice); err != nil {
		t.Fatal(err)
	}
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), []Transaction{fund}))

	zero := wallet.Opening{Value: 0, Blind: make([]byte, 32)}
	zeroCommit, err := wallet.Commit(zero)
	if err != nil {
		t.Fatal(err)
	}
	zeroRange, err := wallet.ProveRange(zero)
	if err != nil {
		t.Fatal(err)
	}
	bobOpen, err := wallet.ProveOpen(pay)
	if err != nil {
		t.Fatal(err)
	}
	before := bc.Account(bob.Address()).Balance
	unshield := Transaction{From: bob.Address(), Amount: payAmt, Fee: testFee, Nonce: 0,
		Confidential: &ConfidentialOp{
			Kind: ConfUnshield, Commit: payCommit, Change: zeroCommit,
			Proof: append(append([]byte{}, zeroRange...), bobOpen...),
		}}
	if err := unshield.Sign(bob); err != nil {
		t.Fatal(err)
	}
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), []Transaction{unshield}))
	if got := bc.Account(bob.Address()).Balance; got != before-testFee+payAmt {
		t.Fatalf("bob public balance %d, want %d", got, before-testFee+payAmt)
	}
	if got := bc.Account(confPoolKey).Balance; got != shieldAmt-payAmt {
		t.Fatalf("pool after unshield = %d, want %d", got, shieldAmt-payAmt)
	}
	if !bc.Supply().Consistent {
		t.Fatal("supply inconsistent after unshield")
	}
}

func TestConfidentialRejectedBeforeActivation(t *testing.T) {
	withoutUpgrade(t, UpgradeConfidential)
	bc := NewBlockchain()
	alice, _ := wallet.New()
	miner, _ := wallet.New()
	mustAdd(t, bc, mineOn(t, bc, alice.Address(), nil))
	matureCoinbase(t, bc)

	blind, _ := wallet.NewBlind()
	open := wallet.Opening{Value: 1000, Blind: blind}
	commit, _ := wallet.Commit(open)
	rp, err := wallet.ProveRange(open)
	if err != nil {
		t.Fatal(err)
	}
	opn, err := wallet.ProveOpen(open)
	if err != nil {
		t.Fatal(err)
	}
	tx := Transaction{From: alice.Address(), Amount: 1000, Fee: testFee, Nonce: 0,
		Confidential: &ConfidentialOp{Kind: ConfShield, Commit: commit, Proof: append(rp, opn...)}}
	if err := tx.Sign(alice); err != nil {
		t.Fatal(err)
	}
	if err := bc.AddBlock(mineOn(t, bc, miner.Address(), []Transaction{tx})); err == nil {
		t.Fatal("confidential shield accepted before the upgrade")
	}
}

func TestStealthTransferAccepted(t *testing.T) {
	withUpgradeAt(t, UpgradeConfidential, 0)
	bc := NewBlockchain()
	alice, _ := wallet.New()
	miner, _ := wallet.New()
	keys, err := wallet.NewStealthKeys()
	if err != nil {
		t.Fatal(err)
	}
	mustAdd(t, bc, mineOn(t, bc, alice.Address(), nil))
	matureCoinbase(t, bc)

	addr, eph, _, err := wallet.PayStealth(keys.Meta())
	if err != nil {
		t.Fatal(err)
	}
	tx := Transaction{From: alice.Address(), To: addr, Amount: 1000, Fee: testFee, Nonce: 0, Stealth: eph}
	if err := tx.Sign(alice); err != nil {
		t.Fatal(err)
	}
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), []Transaction{tx}))
	if bc.Account(addr).Balance != 1000 {
		t.Fatal("stealth payment did not land")
	}
	if _, _, _, ok := keys.ScanStealth(eph, addr); !ok {
		t.Fatal("recipient could not recognise the payment")
	}
}
