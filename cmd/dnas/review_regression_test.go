package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// ---- bump / cancel ----

// A bump re-signs the old transaction's recipient and amount. The node used to
// be trusted to say what the old transaction was: one answering with a payment
// of everything to itself had it signed and submitted for it.
func TestBumpRefusesATransactionTheNodeMadeUp(t *testing.T) {
	w, _ := wallet.New()
	thief, _ := wallet.New()
	friend, _ := wallet.New()

	real := core.Transaction{From: w.Address(), To: friend.Address(), Amount: core.Coin, Fee: 1000, Nonce: 3}
	if err := real.Sign(w); err != nil {
		t.Fatal(err)
	}
	forged := core.Transaction{From: w.Address(), To: thief.Address(), Amount: 99 * core.Coin, Fee: 1, Nonce: 3}

	answer := forged
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(rw).Encode(map[string]any{"status": "pending", "tx": answer})
	}))
	defer srv.Close()

	if _, err := findReplaceable(srv.URL, real.Hash()); err == nil {
		t.Fatal("a forged, unsigned transaction was accepted as the one to bump")
	}
	// The right txid is not enough either if the signature was stripped: what
	// is re-signed must be something this key already authorized.
	stripped := real
	stripped.Signature = nil
	if err := checkReplaceable(stripped, stripped.Hash()); err == nil {
		t.Fatal("an unsigned transaction was accepted as replaceable")
	}
	// A validly signed transaction that is not the one asked about is refused.
	other := core.Transaction{From: w.Address(), To: thief.Address(), Amount: 5, Fee: 1000, Nonce: 3}
	_ = other.Sign(w)
	answer = other
	if _, err := findReplaceable(srv.URL, real.Hash()); err == nil {
		t.Fatal("a different transaction than the one named was accepted")
	}
	// The honest answer still works.
	answer = real
	got, err := findReplaceable(srv.URL, real.Hash())
	if err != nil || got.Tx.To != friend.Address() {
		t.Fatalf("the genuine pending transaction was refused: %v", err)
	}
}

// ---- channels ----

// The receiver countersigns a refund it has altered so that it can never be
// mined. The funder's check looked at five fields and the signature, so this
// passed, `channel fund` went ahead, and the capacity was the receiver's to
// hold hostage.
func TestChannelRefusesATamperedRefund(t *testing.T) {
	funder, receiver, fc, _ := channelPair(t)
	honest := fc.buildRefund()
	if err := signChannelTx(&honest, funder); err != nil {
		t.Fatal(err)
	}

	tamper := map[string]func(*core.Transaction){
		"expiry before the lock": func(tx *core.Transaction) { tx.Expiry = fc.Expiry - 1 },
		"expiry at the lock":     func(tx *core.Transaction) { tx.Expiry = fc.Expiry },
		"a fee payer":            func(tx *core.Transaction) { tx.FeePayer = receiver.Address() },
		"an asset":               func(tx *core.Transaction) { tx.AssetID = "tok0000" },
		"another memo":           func(tx *core.Transaction) { tx.Memo = "x" },
	}
	for name, mutate := range tamper {
		evil := honest
		mutate(&evil)
		evil.Signatures = nil
		if err := signChannelTx(&evil, receiver); err != nil {
			t.Fatal(err)
		}
		if err := checkRefund(fc, evil); err == nil {
			t.Errorf("a refund with %s, countersigned by the receiver, was accepted", name)
		}
		armed := *fc
		armed.Refund = &evil
		if armed.refundArmed() {
			t.Errorf("a refund with %s arms the channel", name)
		}
	}

	good := honest
	if err := signChannelTx(&good, receiver); err != nil {
		t.Fatal(err)
	}
	if err := checkRefund(fc, good); err != nil {
		t.Fatalf("the genuine countersigned refund was refused: %v", err)
	}
	fc.Refund = &good
	if !fc.refundArmed() {
		t.Fatal("the genuine countersigned refund does not arm the channel")
	}
}

// The mirror image: the funder signs a settlement that looks like a payment and
// can never confirm, and takes everything back at expiry.
func TestChannelRefusesASettlementThatCannotConfirm(t *testing.T) {
	funder, _, fc, rc := channelPair(t)
	const paid = 3 * core.Coin
	tamper := map[string]func(*core.Transaction){
		"an expiry":    func(tx *core.Transaction) { tx.Expiry = 10 },
		"a fee payer":  func(tx *core.Transaction) { tx.FeePayer = funder.Address() },
		"an asset":     func(tx *core.Transaction) { tx.AssetID = "tok0000" },
		"another memo": func(tx *core.Transaction) { tx.Memo = "x" },
	}
	for name, mutate := range tamper {
		tx, err := fc.buildSettlement(paid)
		if err != nil {
			t.Fatal(err)
		}
		mutate(&tx)
		if err := signChannelTx(&tx, funder); err != nil {
			t.Fatal(err)
		}
		if err := checkSettlement(rc, tx, paid); err == nil {
			t.Errorf("a settlement with %s was accepted as a payment", name)
		}
	}
	// Outputs that wrap around to the channel's total are not a distribution of it.
	wrap, _ := fc.buildSettlement(paid)
	wrap.Outputs = []core.Output{
		{To: rc.Receiver, Amount: paid},
		{To: rc.Funder, Amount: ^uint64(0)},
		{To: rc.Funder, Amount: rc.spendable() - paid + 1},
	}
	_ = signChannelTx(&wrap, funder)
	if err := checkSettlement(rc, wrap, paid); err == nil {
		t.Error("a settlement whose outputs overflow was accepted")
	}

	good, _ := fc.buildSettlement(paid)
	if err := signChannelTx(&good, funder); err != nil {
		t.Fatal(err)
	}
	if err := checkSettlement(rc, good, paid); err != nil {
		t.Fatalf("the genuine settlement was refused: %v", err)
	}
}

// Every channel transaction is signed for nonce 0 of an address derived from
// the two keys alone, so a second channel between the same keys is dead on
// arrival — and funding it used to go ahead.
func TestChannelFundingRequiresAFreshChannelAddress(t *testing.T) {
	if err := checkChannelFresh(core.Account{}); err != nil {
		t.Fatalf("an unused address was refused: %v", err)
	}
	if err := checkChannelFresh(core.Account{Nonce: 1}); err == nil {
		t.Error("an address that already spent the channel nonce was accepted")
	}
	if err := checkChannelFresh(core.Account{Balance: 5}); err == nil {
		t.Error("an address already holding coin was accepted")
	}
}

func TestChannelAcceptCanProveTheChannelIsBacked(t *testing.T) {
	_, _, _, rc := channelPair(t)
	funded := core.Account{Balance: rc.Capacity}
	if err := checkChannelBacked(rc, funded, 10); err != nil {
		t.Fatalf("a funded channel well before expiry was refused: %v", err)
	}
	if err := checkChannelBacked(rc, core.Account{}, 10); err == nil {
		t.Error("an unfunded channel was accepted")
	}
	if err := checkChannelBacked(rc, core.Account{Balance: rc.Capacity - 1}, 10); err == nil {
		t.Error("an underfunded channel was accepted")
	}
	if err := checkChannelBacked(rc, core.Account{Balance: rc.Capacity, Nonce: 1}, 10); err == nil {
		t.Error("a channel address that was already spent from was accepted")
	}
	if err := checkChannelBacked(rc, funded, rc.Expiry-1); err == nil {
		t.Error("a channel whose refund is valid in the next block was accepted")
	}
}

// ---- light client ----

// reviewChain is a small chain in which alice pays bob 5 and then 2 coin, in two
// separate blocks.
func reviewChain(t *testing.T) (bc *core.Blockchain, bob *wallet.Wallet, payHeights []uint64) {
	t.Helper()
	bc = core.NewBlockchain()
	alice, _ := wallet.New()
	bob, _ = wallet.New()
	sink, _ := wallet.New()
	mine := func(miner string, txs []core.Transaction) {
		tip := bc.Tip()
		baseFee := bc.NextBaseFee()
		cb := core.NewCoinbase(miner, core.CoinbaseAmount(tip.Index+1, txs, baseFee))
		b := core.Block{
			Index: tip.Index + 1, Timestamp: tip.Timestamp + 1,
			Transactions: append([]core.Transaction{cb}, txs...),
			PrevHash:     tip.Hash, BaseFee: baseFee, Bits: bc.NextBits(),
		}
		b.StateRoot, _ = bc.NextStateRoot(b)
		mined, ok := core.Mine(b, nil)
		if !ok {
			t.Fatal("mine aborted")
		}
		if err := bc.AddBlock(mined); err != nil {
			t.Fatal(err)
		}
	}
	payTo := func(to string, amount, nonce uint64) core.Transaction {
		tx := core.Transaction{From: alice.Address(), To: to, Amount: amount, Fee: core.Coin, Nonce: nonce}
		if err := tx.Sign(alice); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	mine(alice.Address(), nil)
	for i := 0; i < core.CoinbaseMaturity; i++ {
		mine(sink.Address(), nil)
	}
	// Three transactions, so the block's merkle tree has an odd layer and its
	// last transaction — the payment to bob — can be repeated without changing
	// the root.
	mine(sink.Address(), []core.Transaction{payTo(sink.Address(), core.Coin, 0), payTo(bob.Address(), 5*core.Coin, 1)})
	payHeights = append(payHeights, bc.Height())
	mine(sink.Address(), nil)
	mine(sink.Address(), []core.Transaction{payTo(bob.Address(), 2*core.Coin, 2)})
	payHeights = append(payHeights, bc.Height())
	mine(sink.Address(), nil)
	return bc, bob, payHeights
}

// The merkle root does not pin the transaction list: an odd layer duplicates
// its last node, so a real block with its last transaction repeated has the same
// root. Bodies were authenticated by root alone, and a repeated payment was
// counted twice — enough to settle a half-paid invoice.
func TestLightClientRejectsABodyWithARepeatedTransaction(t *testing.T) {
	w, _ := wallet.New()
	v, _ := wallet.New()
	mk := func(n uint64) core.Transaction {
		tx := core.Transaction{From: w.Address(), To: v.Address(), Amount: 5 * core.Coin, Fee: 1000, Nonce: n}
		_ = tx.Sign(w)
		return tx
	}
	txs := []core.Transaction{mk(0), mk(1), mk(2)}
	hdr := core.Header{Index: 7, Hash: "h", MerkleRoot: core.MerkleRoot(txs)}
	honest := core.Block{Index: 7, Hash: "h", Transactions: txs}
	mutated := honest
	mutated.Transactions = append(append([]core.Transaction(nil), txs...), txs[2])
	if core.MerkleRoot(mutated.Transactions) != hdr.MerkleRoot {
		t.Fatal("the mutation does not preserve the merkle root, so this test proves nothing")
	}
	if err := authenticateBlock(honest, hdr); err != nil {
		t.Fatalf("the honest body was refused: %v", err)
	}
	if err := authenticateBlock(mutated, hdr); err == nil {
		t.Fatal("a body with a repeated transaction was authenticated")
	}
}

// The wallet's own sync used an inline copy of the body check; it has to be the
// same check.
func TestSPVWalletSyncRejectsARepeatedTransaction(t *testing.T) {
	bc, bob, pays := reviewChain(t)
	fetch := func(h uint64) (core.Block, error) {
		b, _ := bc.BlockAt(h)
		if h == pays[0] {
			// [coinbase, x, pay] -> [coinbase, x, pay, pay]: same root.
			last := b.Transactions[len(b.Transactions)-1]
			b.Transactions = append(append([]core.Transaction(nil), b.Transactions...), last)
		}
		return b, nil
	}
	b, _ := bc.BlockAt(pays[0])
	mut, _ := fetch(pays[0])
	if core.MerkleRoot(mut.Transactions) != b.MerkleRoot {
		t.Fatal("the mutation does not preserve the merkle root, so this test proves nothing")
	}
	sw := newSPVWallet()
	sw.addAddress(bob.Address())
	if err := sw.sync(bc.Headers(), buildFilters(bc), fetch); err == nil {
		t.Fatalf("a mutated body was folded into the wallet (bob received %d)", sw.Balances[bob.Address()].Received)
	}
}

// A sync that failed part-way had already folded the earlier blocks into the
// balances but left the cursor behind them; `add` and `import` save after a
// failed sync, so the next run folded those blocks again and every payment
// showed twice.
func TestSPVWalletPartialSyncIsNotCountedTwice(t *testing.T) {
	bc, bob, pays := reviewChain(t)
	good := func(h uint64) (core.Block, error) { b, _ := bc.BlockAt(h); return b, nil }
	flaky := func(h uint64) (core.Block, error) {
		if h == pays[1] {
			return core.Block{}, errors.New("timeout")
		}
		return good(h)
	}
	sw := newSPVWallet()
	sw.addAddress(bob.Address())
	if err := sw.sync(bc.Headers(), buildFilters(bc), flaky); err == nil {
		t.Fatal("the failing fetch was not reported")
	}
	if sw.Scanned != pays[1]-1 {
		t.Fatalf("after failing at %d the cursor is at %d, want %d", pays[1], sw.Scanned, pays[1]-1)
	}
	if err := sw.sync(bc.Headers(), buildFilters(bc), good); err != nil {
		t.Fatal(err)
	}
	if got := sw.Balances[bob.Address()].Received; got != 7*core.Coin {
		t.Fatalf("bob received %d after a retried sync, want %d", got, 7*core.Coin)
	}
	if sw.Scanned != bc.Height() {
		t.Fatalf("scanned to %d, want the tip %d", sw.Scanned, bc.Height())
	}
}

// A reorg onto a heavier but SHORTER branch leaves the scanned height above the
// tip. That was not treated as a reorg, so entries from the orphaned blocks
// stayed in the wallet.
func TestSPVWalletResetsWhenTheChainIsShorterThanItsScan(t *testing.T) {
	bc, bob, pays := reviewChain(t)
	fetch := func(h uint64) (core.Block, error) { b, _ := bc.BlockAt(h); return b, nil }
	sw := newSPVWallet()
	sw.addAddress(bob.Address())
	if err := sw.sync(bc.Headers(), buildFilters(bc), fetch); err != nil {
		t.Fatal(err)
	}
	// The chain is now only as long as the block before the second payment.
	short := bc.Headers()[:pays[1]]
	if err := sw.sync(short, buildFilters(bc)[:pays[1]], fetch); err != nil {
		t.Fatal(err)
	}
	if got := sw.Balances[bob.Address()].Received; got != 5*core.Coin {
		t.Fatalf("bob received %d on the shorter chain, want %d (the second payment is gone)", got, 5*core.Coin)
	}
	if sw.Scanned != pays[1]-1 || sw.ScannedHash != short[len(short)-1].Hash {
		t.Fatalf("cursor at %d (%s), want the shorter tip %d", sw.Scanned, sw.ScannedHash, pays[1]-1)
	}
}

// ---- nonces ----

// The local counter only ever went up. A pending transaction that was dropped
// left it ahead of the chain for good, and every later send was refused for
// leaving a nonce gap.
func TestSPVWalletNonceComesBackDownWhenNothingIsPending(t *testing.T) {
	addr := "dnas-any"
	var view core.PendingView
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if fail || !strings.HasPrefix(r.URL.Path, "/pending/") {
			http.Error(rw, "nope", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(rw).Encode(view)
	}))
	defer srv.Close()

	sw := newSPVWallet()
	sw.recordSent(addr, 6) // local counter: 7

	view = core.PendingView{NextNonce: 5} // nothing queued, chain at 5
	if got := sw.reconciledNonce(srv.URL, addr, 5); got != 5 {
		t.Fatalf("with nothing pending the next nonce is %d, want the proven 5", got)
	}
	view = core.PendingView{NextNonce: 6} // one still queued
	if got := sw.reconciledNonce(srv.URL, addr, 5); got != 6 {
		t.Fatalf("with one pending the next nonce is %d, want 6", got)
	}
	view = core.PendingView{NextNonce: 2} // a node claiming less than is proven
	if got := sw.reconciledNonce(srv.URL, addr, 5); got != 5 {
		t.Fatalf("a node's claim moved the nonce to %d, below the proven 5", got)
	}
	view = core.PendingView{NextNonce: 50} // or more than was ever sent
	if got := sw.reconciledNonce(srv.URL, addr, 5); got != 7 {
		t.Fatalf("a node's claim moved the nonce UP to %d", got)
	}
	fail = true // cannot tell: stay cautious
	if got := sw.reconciledNonce(srv.URL, addr, 5); got != 7 {
		t.Fatalf("with the node unreachable the next nonce is %d, want the local 7", got)
	}
}

// Bumping an earlier transaction re-uses its nonce; recording that must not pull
// the counter back under the later ones still pending.
func TestRecordSentNeverLowersTheNonce(t *testing.T) {
	sw := newSPVWallet()
	sw.recordSent("a", 9)
	sw.recordSent("a", 4) // a bump of nonce 4
	if got := sw.nextNonce("a", 0); got != 10 {
		t.Fatalf("next nonce after bumping an earlier transaction = %d, want 10", got)
	}
}

// ---- state files ----

// A wallet file that would not parse was treated as no wallet, and the next
// command saved an empty one over it.
func TestSPVWalletRefusesAStateFileItCannotRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spvwallet.json")
	if sw, err := loadSPVWallet(path); err != nil || sw == nil || len(sw.Addresses) != 0 {
		t.Fatalf("a missing file should be a fresh wallet, got %v %v", sw, err)
	}
	if err := os.WriteFile(path, []byte(`{"addresses":["dnasab`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSPVWallet(path); err == nil {
		t.Fatal("a truncated wallet file was loaded as an empty wallet")
	}
}

func TestSPVStateFilesArePrivateAndLeaveNoTempFile(t *testing.T) {
	dir := t.TempDir()
	wpath := filepath.Join(dir, "spvwallet.json")
	sw := newSPVWallet()
	sw.addAddress("dnas-any")
	if err := sw.save(wpath); err != nil {
		t.Fatal(err)
	}
	cpath := filepath.Join(dir, "headers.json")
	c := loadHeaderCache(cpath)
	if err := c.save(cpath); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{wpath, cpath} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s is mode %o, want 600", filepath.Base(p), perm)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("saving left %d files behind, want just the two", len(entries))
	}
}

// ---- backup ----

// `backup restore` refuses a whole bundle over one name with a directory in it,
// so `backup save -add keys/cold.json` made a backup that could not be restored.
func TestBackupSaveRefusesANameRestoreWouldRefuse(t *testing.T) {
	dir := t.TempDir()
	w, _ := wallet.New()
	if err := w.Save(filepath.Join(dir, "wallet.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := w.Save(filepath.Join(dir, "keys", "cold.json")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"keys/cold.json", "../wallet.json", `keys\cold.json`} {
		if _, err := collectBackup(dir, []string{bad}); err == nil {
			t.Errorf("-add %q was accepted into a bundle restore would refuse", bad)
		}
	}
	bundle, err := collectBackup(dir, []string{"wallet.json"})
	if err != nil {
		t.Fatal(err)
	}
	for name := range bundle.Files {
		if !safeBackupName(name) {
			t.Errorf("bundle holds %q, which restore refuses", name)
		}
	}
}

// An invoice seed is a mnemonic every invoice address derives from; the backup
// sniff knew only the two key-file shapes and left it out.
func TestBackupPicksUpAMnemonicSeedFile(t *testing.T) {
	dir := t.TempDir()
	seed := `{"version":1,"network":"regtest","mnemonic":"abandon abandon abandon"}`
	if err := os.WriteFile(filepath.Join(dir, "shop-seed.json"), []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := keyFilesIn(dir)["shop-seed.json"]; !ok {
		t.Fatal("a mnemonic seed file was not recognised as key material")
	}
}
