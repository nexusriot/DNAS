package main

import (
	"testing"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

func biPair(t *testing.T) (a, b *wallet.Wallet, ac, bc *biChannel) {
	t.Helper()
	a, _ = wallet.New()
	b, _ = wallet.New()
	const (
		contribA = 5 * core.Coin
		contribB = 5 * core.Coin
		fee      = core.Coin / 1000
		delay    = 20
		timeout  = 100
	)
	var err error
	ac, err = newBiChannel(roleA, a, b.PublicKeyHex(), contribA, contribB, fee, delay, timeout, false)
	if err != nil {
		t.Fatal(err)
	}
	bc, err = newBiChannel(roleB, b, a.PublicKeyHex(), contribA, contribB, fee, delay, timeout, false)
	if err != nil {
		t.Fatal(err)
	}
	bc.TheirRevHash = ac.MyRevHash
	return a, b, ac, bc
}

func armOpening(t *testing.T, a, b *wallet.Wallet, ac, bc *biChannel) {
	t.Helper()
	closeA, err := ac.currentClose()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkBiClose(bc, closeA, roleA, 0, ac.BalA, ac.BalB, ac.Timeout, bc.hashA(), bc.hashB(), ""); err != nil {
		t.Fatal(err)
	}
	if err := signChannelTx(&closeA, b); err != nil {
		t.Fatal(err)
	}
	ac.TheirRevHash = bc.MyRevHash
	if err := checkBiClose(ac, closeA, roleA, 0, ac.BalA, ac.BalB, ac.Timeout, ac.hashA(), ac.hashB(), ac.theirPub()); err != nil {
		t.Fatal(err)
	}
	ac.Close = &closeA

	closeB, err := bc.currentClose()
	if err != nil {
		t.Fatal(err)
	}
	if err := signChannelTx(&closeB, a); err != nil {
		t.Fatal(err)
	}
	bc.Close = &closeB
	if !ac.armed() || !bc.armed() {
		t.Fatal("opening handshake did not arm both sides")
	}
}

func TestBiPartiesDeriveTheSameChannel(t *testing.T) {
	_, _, ac, bc := biPair(t)
	if ac.Address != bc.Address {
		t.Fatalf("A sees %s, B sees %s", ac.Address, bc.Address)
	}
	if ac.PartyA != bc.PartyA || ac.PartyB != bc.PartyB {
		t.Fatal("the two sides disagree about who is who")
	}
}

func TestBiClosesPayTheRemotePartyDirectly(t *testing.T) {
	_, _, ac, bc := biPair(t)
	ac.TheirRevHash = bc.MyRevHash

	closeA, err := ac.buildClose(roleA, 0, ac.BalA, ac.BalB, ac.Timeout, ac.hashA(), ac.hashB())
	if err != nil {
		t.Fatal(err)
	}
	closeB, err := ac.buildClose(roleB, 0, ac.BalA, ac.BalB, ac.Timeout, ac.hashA(), ac.hashB())
	if err != nil {
		t.Fatal(err)
	}
	if sameChannelTx(closeA, closeB) == nil {
		t.Fatal("the two closes of one state are the same transaction")
	}
	if len(closeA.Outputs) != 2 || closeA.Outputs[0].To != ac.PartyB {
		t.Fatalf("A's close should pay B immediately, got %+v", closeA.Outputs)
	}
	htlcA, _, _, err := ac.htlcOf(ac.PartyA, ac.Timeout, ac.MyRevHash)
	if err != nil {
		t.Fatal(err)
	}
	if closeA.Outputs[1].To != htlcA {
		t.Fatalf("A's close delayed output %s, want HTLC %s", closeA.Outputs[1].To, htlcA)
	}
	if len(closeB.Outputs) != 2 || closeB.Outputs[0].To != ac.PartyA {
		t.Fatalf("B's close should pay A immediately, got %+v", closeB.Outputs)
	}
}

func TestBiNotArmedUntilTheCounterpartySigns(t *testing.T) {
	a, b, ac, bc := biPair(t)
	closeA, err := ac.currentClose()
	if err != nil {
		t.Fatal(err)
	}
	ac.Close = &closeA
	if ac.armed() {
		t.Fatal("an unsigned close was treated as armed")
	}
	if err := signChannelTx(&closeA, a); err != nil {
		t.Fatal(err)
	}
	ac.Close = &closeA
	if ac.armed() {
		t.Fatal("my own signature was treated as the counterparty's")
	}
	armOpening(t, a, b, ac, bc)
}

func TestBiUpdateRevokesThePreviousState(t *testing.T) {
	a, b, ac, bc := biPair(t)
	armOpening(t, a, b, ac, bc)

	oldTheirHash := ac.TheirRevHash
	oldSecret := bc.MyRevSecret
	pay := core.Coin
	newBalA, newBalB := ac.BalA-pay, ac.BalB+pay

	aSecret, aHash, err := newRevSecret()
	if err != nil {
		t.Fatal(err)
	}
	bSecret, bHash, err := newRevSecret()
	if err != nil {
		t.Fatal(err)
	}
	timeout := ac.Timeout + 5
	ac.Pending = &biPending{Seq: 1, BalA: newBalA, BalB: newBalB, Timeout: timeout, MyRevSecret: aSecret, MyRevHash: aHash, IProposed: true}
	bc.Pending = &biPending{Seq: 1, BalA: newBalA, BalB: newBalB, Timeout: timeout, MyRevSecret: bSecret, MyRevHash: bHash, TheirRevHash: aHash}

	hashA, hashB := hashesOf(roleB, bHash, aHash)
	theirClose, err := bc.buildClose(roleA, 1, newBalA, newBalB, timeout, hashA, hashB)
	if err != nil {
		t.Fatal(err)
	}
	if err := signChannelTx(&theirClose, b); err != nil {
		t.Fatal(err)
	}
	ac.Pending.TheirRevHash = bHash
	if err := checkBiClose(ac, theirClose, roleA, 1, newBalA, newBalB, timeout, aHash, bHash, ac.theirPub()); err != nil {
		t.Fatal(err)
	}
	ac.Pending.Close = &theirClose

	myClose, err := bc.buildClose(roleB, 1, newBalA, newBalB, timeout, hashA, hashB)
	if err != nil {
		t.Fatal(err)
	}
	if err := signChannelTx(&myClose, a); err != nil {
		t.Fatal(err)
	}
	bc.Pending.Close = &myClose

	got, err := hashOfSecret(ac.MyRevSecret)
	if err != nil || got != bc.TheirRevHash {
		t.Fatal("A's opening secret does not match the hash B stored")
	}
	bc.TheirRevoked[seqKey(0)] = ac.MyRevSecret
	promotePending(bc)
	ac.TheirRevoked[seqKey(0)] = oldSecret
	promotePending(ac)

	if ac.Seq != 1 || ac.BalA != newBalA || !ac.armed() || !bc.armed() {
		t.Fatalf("update did not settle: seq %d balA %d armed %v/%v", ac.Seq, ac.BalA, ac.armed(), bc.armed())
	}
	if _, ok := ac.theirSecret(0); !ok {
		t.Fatal("A did not keep B's revocation of state 0")
	}
	if ac.RevokedMeta[0].TheirHash != oldTheirHash {
		t.Fatal("revoked meta lost the previous hash")
	}
	oldHTLC, _, _, err := ac.htlcOf(ac.PartyB, ac.RevokedMeta[0].Timeout, ac.RevokedMeta[0].TheirHash)
	if err != nil {
		t.Fatal(err)
	}
	newHTLC, _, _, err := ac.htlcOf(ac.PartyB, ac.Timeout, ac.TheirRevHash)
	if err != nil {
		t.Fatal(err)
	}
	if oldHTLC == newHTLC {
		t.Fatal("a revoked close and the current close pay the same HTLC")
	}
}

func TestBiRefusesADustBalance(t *testing.T) {
	_, _, ac, bc := biPair(t)
	ac.TheirRevHash = bc.MyRevHash
	_, err := ac.buildClose(roleA, 0, ac.Fee, ac.ContribA+ac.ContribB-ac.Fee, ac.Timeout, ac.hashA(), ac.hashB())
	if err == nil {
		t.Fatal("a balance that cannot pay the HTLC sweep fee was accepted")
	}
}

func TestBiRefusesASelfChannel(t *testing.T) {
	w, _ := wallet.New()
	if _, err := newBiChannel(roleA, w, w.PublicKeyHex(), core.Coin, core.Coin, 1, 10, 20, false); err == nil {
		t.Fatal("a channel with itself was allowed")
	}
}

func TestBiRelativeClosesUseADelayAddress(t *testing.T) {
	a, b := mustWallets(t)
	ac, err := newBiChannel(roleA, a, b.PublicKeyHex(), 5*core.Coin, 5*core.Coin, core.Coin/1000, 20, 100, true)
	if err != nil {
		t.Fatal(err)
	}
	bc, err := newBiChannel(roleB, b, a.PublicKeyHex(), 5*core.Coin, 5*core.Coin, core.Coin/1000, 20, 100, true)
	if err != nil {
		t.Fatal(err)
	}
	ac.TheirRevHash = bc.MyRevHash
	bc.TheirRevHash = ac.MyRevHash
	if ac.Timeout != 0 || !ac.Relative {
		t.Fatal("a relative channel kept an absolute timeout")
	}
	abs, _, _, err := ac.htlcOf(ac.PartyA, 100, ac.MyRevHash)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := wallet.HTLCDelayAddress(ac.MyRevHash, ac.pubB(), ac.pubA(), 20)
	if err != nil {
		t.Fatal(err)
	}
	if abs != rel {
		t.Fatalf("relative close HTLC %s, want delay address %s", abs, rel)
	}
	closeA, err := ac.currentClose()
	if err != nil {
		t.Fatal(err)
	}
	if len(closeA.Outputs) != 2 || closeA.Outputs[1].To != rel {
		t.Fatalf("relative close outputs %+v", closeA.Outputs)
	}
}

func TestBiSettlePaysBothPartiesDirectly(t *testing.T) {
	_, _, ac, _ := biPair(t)
	tx, err := ac.buildSettle()
	if err != nil {
		t.Fatal(err)
	}
	if len(tx.Outputs) != 2 {
		t.Fatalf("settle outputs %+v", tx.Outputs)
	}
	if tx.Outputs[0].To != ac.PartyA || tx.Outputs[0].Amount != ac.BalA {
		t.Fatalf("settle did not pay A: %+v", tx.Outputs[0])
	}
	if tx.Outputs[1].To != ac.PartyB || tx.Outputs[1].Amount != ac.BalB {
		t.Fatalf("settle did not pay B: %+v", tx.Outputs[1])
	}
	ac.Pending = &biPending{Seq: 1}
	if _, err := ac.buildSettle(); err == nil {
		t.Fatal("settle was allowed while an update was pending")
	}
}

func mustWallets(t *testing.T) (*wallet.Wallet, *wallet.Wallet) {
	t.Helper()
	a, _ := wallet.New()
	b, _ := wallet.New()
	return a, b
}
