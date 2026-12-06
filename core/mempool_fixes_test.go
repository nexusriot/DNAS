package core

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/wallet"
)

// fundSenders mines one block on bc that pays each wallet `amount` from funder
// (whose coin must already be mature), starting at funder's nonce.
func fundSenders(t *testing.T, bc *Blockchain, funder *wallet.Wallet, amount uint64, ws ...*wallet.Wallet) {
	t.Helper()
	nonce := bc.Account(funder.Address()).Nonce
	var txs []Transaction
	for i, w := range ws {
		txs = append(txs, signedTx(t, funder, w.Address(), amount, testFee, nonce+uint64(i)))
	}
	mustAdd(t, bc, mineOn(t, bc, funder.Address(), txs))
}

// Regression (ANALYSIS Tier 0 #1): the per-sponsor fee total was a plain add,
// so a second sponsored transaction carrying a fee near 2^64 wrapped the total
// to a small number and was admitted.
func TestSponsorFeeTotalCannotWrap(t *testing.T) {
	withUpgrade(t, UpgradeFeeSponsor)
	sponsor, _ := wallet.New()
	a, _ := wallet.New()
	b, _ := wallet.New()
	r, _ := wallet.New()
	bc, mp := fundedPool(t, sponsor)
	fundSenders(t, bc, sponsor, Coin, a, b)

	first := sponsoredTx(t, a, sponsor, r.Address(), 2*DustThreshold, testFee, 0)
	if ok, err := mp.Add(first); !ok || err != nil {
		t.Fatalf("honest sponsored tx: ok=%v err=%v", ok, err)
	}
	// committed (testFee) + this fee wraps to 100.
	huge := ^uint64(0) - testFee + 1 + 100
	evil := sponsoredTx(t, b, sponsor, r.Address(), 2*DustThreshold, huge, 0)
	if ok, err := mp.Add(evil); ok || err == nil {
		t.Fatalf("a fee that wraps the sponsor's total was admitted (ok=%v err=%v)", ok, err)
	}
	if got := mp.PendingView(sponsor.Address()).SponsoredFees; got != testFee {
		t.Fatalf("sponsored total = %d, want %d", got, testFee)
	}
}

// The running-total check itself must refuse a wrap even for a fee inside the
// money range (the total could only get there by many admissions, which the
// MaxMoney bound makes unreachable — this pins the checked add regardless).
func TestSponsorAffordableUsesCheckedAdd(t *testing.T) {
	withUpgrade(t, UpgradeFeeSponsor)
	sponsor, _ := wallet.New()
	a, _ := wallet.New()
	r, _ := wallet.New()
	bc, mp := fundedPool(t, sponsor)
	fundSenders(t, bc, sponsor, Coin, a)

	mp.mu.Lock()
	mp.sponsored[sponsor.Address()] = ^uint64(0) - 10
	err := mp.sponsorAffordableLocked(sponsoredTx(t, a, sponsor, r.Address(), 2*DustThreshold, testFee, 0), "")
	mp.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("want an overflow refusal, got %v", err)
	}
}

func TestAdmissionRefusesFeesAboveMoneySupply(t *testing.T) {
	alice, _ := wallet.New()
	bob, _ := wallet.New()
	_, mp := fundedPool(t, alice)
	if MaxMoney == 0 || MaxMoney > 1<<53 {
		t.Fatalf("MaxMoney = %d looks wrong", MaxMoney)
	}
	tx := signedTx(t, alice, bob.Address(), DustThreshold, MaxMoney+1, 0)
	if _, err := mp.Add(tx); err == nil || !strings.Contains(err.Error(), "money supply") {
		t.Fatalf("fee above MaxMoney: got %v", err)
	}
	tx = signedTx(t, alice, bob.Address(), MaxMoney, testFee, 0)
	if _, err := mp.Add(tx); err == nil || !strings.Contains(err.Error(), "money supply") {
		t.Fatalf("amount+fee above MaxMoney: got %v", err)
	}
}

func TestAddSatSaturates(t *testing.T) {
	if addSat(^uint64(0)-1, 5) != ^uint64(0) {
		t.Fatal("addSat wrapped")
	}
	if addSat(2, 3) != 5 {
		t.Fatal("addSat broke ordinary addition")
	}
}

// Regression (ANALYSIS Tier 0 #2): Reconcile counted only the confirmed
// balance, so a block that left the parent out evicted the CPFP child.
func TestReconcileKeepsChildSpendingPendingCredit(t *testing.T) {
	alice, _ := wallet.New()
	bob, _ := wallet.New()
	carol, _ := wallet.New()
	bc, mp := fundedPool(t, alice)

	parent := signedTx(t, alice, bob.Address(), 10*Coin, testFee, 0)
	child := signedTx(t, bob, carol.Address(), 4*Coin, testFee, 0)
	for _, tx := range []Transaction{parent, child} {
		if ok, err := mp.Add(tx); !ok || err != nil {
			t.Fatalf("add: ok=%v err=%v", ok, err)
		}
	}
	// A block that does not include the parent.
	mustAdd(t, bc, mineOn(t, bc, alice.Address(), nil))
	if dropped := mp.Reconcile(bc.Height()); dropped != 0 {
		t.Fatalf("Reconcile dropped %d entries; the child is still mineable behind its parent", dropped)
	}
	if _, ok := mp.Get(child.Hash()); !ok {
		t.Fatal("the CPFP child was evicted")
	}
}

// The other direction, and the fixed point: once the parent can no longer be
// mined, the child that relied on its credit must go too — in the same call.
func TestReconcileDropsChildWhenParentDies(t *testing.T) {
	alice, _ := wallet.New()
	bob, _ := wallet.New()
	carol, _ := wallet.New()
	bc, mp := fundedPool(t, alice)

	parent := signedTx(t, alice, bob.Address(), 10*Coin, testFee, 0)
	child := signedTx(t, bob, carol.Address(), 4*Coin, testFee, 0)
	grandchild := signedTx(t, carol, alice.Address(), 1*Coin, testFee, 0)
	for _, tx := range []Transaction{parent, child, grandchild} {
		if ok, err := mp.Add(tx); !ok || err != nil {
			t.Fatalf("add: ok=%v err=%v", ok, err)
		}
	}
	// Alice's nonce 0 is consumed by a different payment: the parent is dead.
	conflict := signedTx(t, alice, carol.Address(), DustThreshold, testFee, 0)
	mustAdd(t, bc, mineOn(t, bc, alice.Address(), []Transaction{conflict}))
	mp.Reconcile(bc.Height())
	if n := mp.Size(); n != 0 {
		t.Fatalf("%d entries survived although none can be mined", n)
	}
}

func TestPendingView(t *testing.T) {
	withUpgrade(t, UpgradeFeeSponsor)
	alice, _ := wallet.New()
	bob, _ := wallet.New()
	carol, _ := wallet.New()
	dave, _ := wallet.New()
	bc, mp := fundedPool(t, alice)
	fundSenders(t, bc, alice, Coin, dave)

	parent := signedTx(t, alice, bob.Address(), 10*Coin, testFee, 1)
	child := signedTx(t, bob, carol.Address(), 4*Coin, testFee, 0)
	// Alice also sponsors dave's payment.
	sponsored := sponsoredTx(t, dave, alice, carol.Address(), 2*DustThreshold, 2*testFee, 0)
	for _, tx := range []Transaction{parent, child, sponsored} {
		if ok, err := mp.Add(tx); !ok || err != nil {
			t.Fatalf("add: ok=%v err=%v", ok, err)
		}
	}

	av := mp.PendingView(alice.Address())
	if av.Queued != 1 || av.NextNonce != 2 || av.ConfirmedNonce != 1 {
		t.Fatalf("alice queue: %+v", av)
	}
	if av.PendingDebit != 10*Coin+testFee || av.SponsoredFees != 2*testFee {
		t.Fatalf("alice debits: %+v", av)
	}
	if av.Spendable != bc.SpendableBalance(alice.Address()) ||
		av.Projected != av.Spendable-av.PendingDebit-av.SponsoredFees {
		t.Fatalf("alice projection: %+v", av)
	}

	bv := mp.PendingView(bob.Address())
	if bv.PendingCredit != 10*Coin || bv.PendingDebit != 4*Coin+testFee {
		t.Fatalf("bob: %+v", bv)
	}
	if bv.Projected != 10*Coin-4*Coin-testFee {
		t.Fatalf("bob projected %d", bv.Projected)
	}
	if len(bv.Txs) != 1 || bv.Txs[0] != child.Hash() {
		t.Fatalf("bob txs %v", bv.Txs)
	}

	cv := mp.PendingView(carol.Address())
	if cv.PendingCredit != 4*Coin+2*DustThreshold || cv.Queued != 0 {
		t.Fatalf("carol: %+v", cv)
	}
}

// SelectTemplate's chain fields come from the same read as its transactions.
func TestSelectTemplateMatchesChain(t *testing.T) {
	alice, _ := wallet.New()
	bob, _ := wallet.New()
	bc, mp := fundedPool(t, alice)
	tx := signedTx(t, alice, bob.Address(), Coin, testFee, 0)
	if ok, err := mp.Add(tx); !ok || err != nil {
		t.Fatal(err)
	}
	tpl := mp.SelectTemplate(bc, 10)
	tip := bc.Tip()
	if tpl.Height != tip.Index+1 || tpl.PrevHash != tip.Hash || tpl.PrevTimestamp != tip.Timestamp {
		t.Fatalf("template parent %+v vs tip %d/%s", tpl, tip.Index, tip.Hash)
	}
	if tpl.BaseFee != bc.NextBaseFee() || tpl.Bits != bc.NextBits() {
		t.Fatal("template base fee / bits disagree with the chain")
	}
	if len(tpl.Txs) != 1 || tpl.Txs[0].Hash() != tx.Hash() {
		t.Fatalf("selected %d", len(tpl.Txs))
	}
}

// Select now holds the chain's read lock for the whole selection. Running it
// against concurrent admissions and block connects must not deadlock (the
// mempool → chain lock order).
func TestSelectDoesNotDeadlockWithAdmissionAndBlocks(t *testing.T) {
	alice, _ := wallet.New()
	bob, _ := wallet.New()
	bc, mp := fundedPool(t, alice)

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			mp.Select(bc, 50)
		}
	}()
	go func() {
		defer wg.Done()
		for n := uint64(0); n < 20; n++ {
			tx := signedTx(t, alice, bob.Address(), DustThreshold, testFee, n)
			_, _ = mp.Add(tx)
			mp.PendingView(alice.Address())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			b, ok := buildBlockAt(bc, bob.Address(), nil, bc.Tip().Timestamp+1)
			if ok {
				_ = bc.AddBlock(b)
			}
			mp.Reconcile(bc.Height())
		}
	}()
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("deadlock: Select / Add / AddBlock did not finish")
	}
}
