package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

// Regression tests for the defects a whole-repository review turned up in this
// package. Each one failed before its fix.

// The coinbase is the one transaction CheckTxSanity never sees, and it could
// pay a name record's (or an asset supply record's) state key. The record then
// held a balance; the next write to it dropped the balance, the block stopped
// conserving supply, and the candidate was refused for a reason that named no
// transaction — so a miner holding a registration of that name could not build
// a block at all.
func TestCoinbaseMayNotPayAReservedStateKey(t *testing.T) {
	miner, _ := wallet.New()
	for _, key := range []string{nameStateKey("victim"), assetSupplyKey(AssetID(miner.Address(), "GOLD", 0))} {
		bc := NewBlockchain()
		mustAdd(t, bc, mineOn(t, bc, miner.Address(), nil))
		err := tryBlock(t, bc, key)
		if err == nil {
			t.Fatalf("a block paying its reward to the state key %q was accepted: %+v", key, bc.Account(key))
		}
		if !strings.Contains(err.Error(), "coinbase may not pay") {
			t.Fatalf("refused for the wrong reason: %v", err)
		}
		if acc := bc.Account(key); !acc.isEmpty() {
			t.Fatalf("the state key holds %+v", acc)
		}
	}
}

// From checkedaddresses the coinbase recipient is an address like any other.
// checkTxAddresses says block application checks it; nothing did.
func TestCoinbaseRecipientIsCheckedOnceAddressesAre(t *testing.T) {
	bc := NewBlockchain()
	miner, _ := wallet.New()
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), nil))
	withUpgradeAt(t, UpgradeCheckedAddresses, bc.Height()+2)

	// Below the activation height a malformed recipient is still what it always was.
	if err := tryBlock(t, bc, "not-an-address"); err != nil {
		t.Fatalf("below the activation height: %v", err)
	}
	if err := tryBlock(t, bc, "not-an-address"); err == nil {
		t.Fatal("a coinbase to a malformed address was accepted with checkedaddresses active")
	}
	if err := tryBlock(t, bc, miner.Address()); err != nil {
		t.Fatalf("a well-formed coinbase recipient: %v", err)
	}
}

// Two shapes passed sanity, were admitted and selected, and failed only when
// the candidate block was applied — which costs the miner the whole candidate.
func TestSanityRefusesWhatApplicationAlwaysRefused(t *testing.T) {
	w, _ := wallet.New()
	to, _ := wallet.New()
	sign := func(tx Transaction) Transaction {
		t.Helper()
		if err := tx.Sign(w); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	digest := make(HexBytes, 32)
	cases := map[string]Transaction{
		"non-fungible issuance with a short digest": sign(Transaction{From: w.Address(), Fee: testFee,
			Issue: &AssetIssue{Ticker: "ART", Supply: 1, Metadata: HexBytes{0xab}}}),
		"non-fungible issuance with a supply of two": sign(Transaction{From: w.Address(), Fee: testFee,
			Issue: &AssetIssue{Ticker: "ART", Supply: 2, Metadata: digest}}),
		"multi-output transfer carrying an asset operation": sign(Transaction{From: w.Address(), Fee: testFee,
			Outputs: []Output{{To: to.Address(), Amount: DustThreshold}},
			AssetOp: &AssetOp{Op: AssetOpMint, Amount: 5, Ticker: "X"}}),
	}
	for name, tx := range cases {
		if err := CheckTxSanity(tx); err == nil {
			t.Errorf("%s passed sanity", name)
		}
	}
	// The well-formed neighbours still pass.
	ok := sign(Transaction{From: w.Address(), Fee: testFee, Issue: &AssetIssue{Ticker: "ART", Supply: 1, Metadata: digest}})
	if err := CheckTxSanity(ok); err != nil {
		t.Fatalf("a well-formed non-fungible issuance: %v", err)
	}
}

// A mint could name an issuance that had not happened yet. Minting a million
// units of the id nonce 2 WILL create, moving them on, and then issuing "a
// supply of 1" at nonce 2 left a committed record of 1 beside a million real
// units — the record a light client is told to trust.
func TestMintMayNotNameAnIssuanceStillAhead(t *testing.T) {
	withUpgradeAt(t, UpgradeAssetOps, 0)
	withUpgradeAt(t, UpgradeAssetSupply, 0)
	alice, _ := wallet.New()
	bob, _ := wallet.New()
	bc := NewBlockchain()
	mustAdd(t, bc, mineOn(t, bc, alice.Address(), nil))
	matureCoinbase(t, bc)

	id := AssetID(alice.Address(), "GOLD", 2)
	sign := func(tx Transaction) Transaction {
		t.Helper()
		if err := tx.Sign(alice); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	mint := sign(Transaction{From: alice.Address(), Fee: testFee, Nonce: 0, AssetID: id,
		AssetOp: &AssetOp{Op: AssetOpMint, Amount: 1_000_000, Ticker: "GOLD", IssueNonce: 2}})
	xfer := assetTransferTx(t, alice, bob.Address(), id, 1_000_000, 1)
	issue := sign(Transaction{From: alice.Address(), Fee: testFee, Nonce: 2, Issue: &AssetIssue{Ticker: "GOLD", Supply: 1}})

	if err := tryBlock(t, bc, alice.Address(), mint, xfer, issue); err == nil {
		rec, _ := bc.AssetSupply(id)
		t.Fatalf("a mint ahead of its issuance was mined: record %+v, bob holds %d", rec, bc.Account(bob.Address()).Assets[id])
	}
	if err := checkTxAtHeight(mint, bc.Height()+1); err == nil {
		t.Fatal("the height rules pass a mint naming a future issuing nonce")
	}
	// The ordinary order is untouched: issue, then mint against it.
	issue0 := sign(Transaction{From: alice.Address(), Fee: testFee, Nonce: 0, Issue: &AssetIssue{Ticker: "GOLD", Supply: 1}})
	mint1 := opTx(t, alice, AssetID(alice.Address(), "GOLD", 0), AssetOpMint, 10, 1)
	if err := tryBlock(t, bc, alice.Address(), issue0, mint1); err != nil {
		t.Fatalf("issue then mint: %v", err)
	}
}

// Below UpgradeAssetSupply the rule does not exist, so an old chain replays.
func TestMintOrderRuleIsTiedToTheSupplyUpgrade(t *testing.T) {
	withoutUpgrade(t, UpgradeAssetSupply)
	w, _ := wallet.New()
	mint := Transaction{From: w.Address(), Fee: testFee, Nonce: 0, AssetID: AssetID(w.Address(), "GOLD", 2),
		AssetOp: &AssetOp{Op: AssetOpMint, Amount: 1, Ticker: "GOLD", IssueNonce: 2}}
	withUpgradeAt(t, UpgradeAssetOps, 0)
	if err := checkTxAtHeight(mint, 10); err != nil {
		t.Fatalf("without the supply upgrade the mint must pass the height rules: %v", err)
	}
}

// Admission checked that a sender could pay in coin and never that it could
// pay in assets, so transfers of an asset nobody holds were admitted, never
// selected, never dropped and never charged — while holding the sender's
// nonces, so its real payments were refused as underpriced replacements.
func TestMempoolRefusesAssetTransactionsThatCanNeverBeMined(t *testing.T) {
	withUpgradeAt(t, UpgradeAssetOps, 0)
	withUpgradeAt(t, UpgradeAssetSupply, 0)
	bc, issuer, id := issuedChain(t) // issuer holds 1000 GOLD; next nonce 1
	bob, _ := wallet.New()
	held := bc.Account(issuer.Address()).Assets[id]
	phantom := AssetID(bob.Address(), "NONE", 7)

	refused := map[string]Transaction{
		"transfer of an asset nobody holds": assetTransferTx(t, issuer, bob.Address(), phantom, 1, 1),
		"transfer of more than the holding": assetTransferTx(t, issuer, bob.Address(), id, held+1, 1),
		"burn of more than the holding":     opTx(t, issuer, id, AssetOpBurn, held+1, 1),
		"mint past the holding cap":         opTx(t, issuer, id, AssetOpMint, MaxAssetSupply, 1),
	}
	for name, tx := range refused {
		mp := NewMempoolWithPolicy(64, 0).UseAccounts(bc)
		if ok, err := mp.Add(tx); ok || err == nil {
			t.Errorf("%s was admitted", name)
		}
	}

	// A run that backs itself is admitted whole: transfer, then burn the rest.
	mp := NewMempoolWithPolicy(64, 0).UseAccounts(bc)
	for i, tx := range []Transaction{
		assetTransferTx(t, issuer, bob.Address(), id, 400, 1),
		opTx(t, issuer, id, AssetOpBurn, held-400, 2),
		opTx(t, issuer, id, AssetOpMint, 50, 3),
		sealTx(t, issuer, id, 4),
	} {
		if ok, err := mp.Add(tx); !ok {
			t.Fatalf("step %d of a self-backing run was refused: %v", i, err)
		}
	}
	// ...and nothing more can be minted behind the seal, or spent twice.
	if ok, _ := mp.Add(opTx(t, issuer, id, AssetOpMint, 1, 5)); ok {
		t.Fatal("a mint queued behind a seal of the same asset was admitted")
	}
	if ok, _ := mp.Add(assetTransferTx(t, issuer, bob.Address(), id, 51, 5)); ok {
		t.Fatal("a transfer of units the run has already spent was admitted")
	}
	// The block built from the run is one the chain accepts.
	sel := mp.Select(bc, 10)
	if len(sel) != 4 {
		t.Fatalf("selected %d of the 4 queued transactions", len(sel))
	}
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), sel))
}

// Units on their way in count: a recipient may queue a spend of an asset a
// still-pending transfer pays it, as it may with coin.
func TestMempoolCountsPendingIncomingAssets(t *testing.T) {
	bc, issuer, id := issuedChain(t)
	bob, _ := wallet.New()
	carol, _ := wallet.New()
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{signedTx(t, issuer, bob.Address(), 5*Coin, testFee, 1)}))

	mp := NewMempoolWithPolicy(64, 0).UseAccounts(bc)
	onward := assetTransferTx(t, bob, carol.Address(), id, 30, 0)
	if ok, _ := mp.Add(onward); ok {
		t.Fatal("bob's transfer was admitted before anything paid him the asset")
	}
	if ok, err := mp.Add(assetTransferTx(t, issuer, bob.Address(), id, 30, 2)); !ok {
		t.Fatalf("issuer -> bob: %v", err)
	}
	if ok, err := mp.Add(onward); !ok {
		t.Fatalf("bob's transfer of units a queued transfer pays him was refused: %v", err)
	}
}

// Reconcile drops what the chain has made unmineable, on the asset side too.
func TestReconcileDropsAssetTransactionsTheChainStranded(t *testing.T) {
	bc, issuer, id := issuedChain(t)
	bob, _ := wallet.New()
	held := bc.Account(issuer.Address()).Assets[id]

	mp := NewMempoolWithPolicy(64, 0).UseAccounts(bc)
	queued := assetTransferTx(t, issuer, bob.Address(), id, held, 2)
	// Admitted behind a payment at nonce 1...
	pay := signedTx(t, issuer, bob.Address(), DustThreshold, testFee, 1)
	for _, tx := range []Transaction{pay, queued} {
		if ok, err := mp.Add(tx); !ok {
			t.Fatalf("add: %v", err)
		}
	}
	// ...but the block that confirms nonce 1 moves the whole holding instead.
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{assetTransferTx(t, issuer, bob.Address(), id, held, 1)}))
	mp.Reconcile(bc.Height())
	if _, still := mp.Get(queued.Hash()); still {
		t.Fatal("a transfer of units the sender no longer holds survived Reconcile")
	}
}

// A transaction that is finally refused must leave the pool as it found it. It
// used to evict victims one at a time and keep the evictions when a later
// victim out-bid it.
func TestRefusedTransactionEvictsNothing(t *testing.T) {
	withUpgradeAt(t, UpgradeMultiOutput, 0)
	ws := make([]*wallet.Wallet, 4)
	for i := range ws {
		ws[i], _ = wallet.New()
	}
	bc := NewBlockchain()
	mustAdd(t, bc, mineOn(t, bc, ws[0].Address(), nil))
	matureCoinbase(t, bc)
	var fund []Transaction
	for i := 1; i < 4; i++ {
		fund = append(fund, signedTx(t, ws[0], ws[i].Address(), 10*Coin, testFee, uint64(i-1)))
	}
	mustAdd(t, bc, mineOn(t, bc, ws[0].Address(), fund))

	cheap := signedTx(t, ws[1], ws[0].Address(), DustThreshold, 1000, 0)
	dear := signedTx(t, ws[2], ws[0].Address(), DustThreshold, 100*testFee, 0)
	mp := NewMempoolWithLimits(100, cheap.Size()+dear.Size()+10, 0).UseAccounts(bc)
	for _, tx := range []Transaction{cheap, dear} {
		if ok, err := mp.Add(tx); !ok {
			t.Fatalf("seed the pool: %v", err)
		}
	}
	bytesBefore := mp.Bytes()

	// Needs the room of both, out-bids only the cheap one.
	outs := make([]Output, 20)
	for i := range outs {
		outs[i] = Output{To: ws[0].Address(), Amount: DustThreshold}
	}
	big := Transaction{From: ws[3].Address(), Fee: testFee, Nonce: 0, Outputs: outs}
	if err := big.Sign(ws[3]); err != nil {
		t.Fatal(err)
	}
	if r := txRate(big); !(r > txRate(cheap) && r < txRate(dear)) {
		t.Fatalf("fixture: the arrival's rate %v must sit between %v and %v", r, txRate(cheap), txRate(dear))
	}
	if ok, err := mp.Add(big); ok || err == nil {
		t.Fatal("fixture: the arrival was meant to be refused")
	}
	if _, ok := mp.Get(cheap.Hash()); !ok {
		t.Fatal("a refused transaction evicted one that was queued")
	}
	if mp.Size() != 2 || mp.Bytes() != bytesBefore {
		t.Fatalf("pool is %d txs / %d bytes after a refused add, was 2 / %d", mp.Size(), mp.Bytes(), bytesBefore)
	}
	// The restored entry is back in every index, not just the hash map.
	if mp.bySender[ws[1].Address()][0] != cheap.Hash() {
		t.Fatal("the restored transaction is missing from its sender's nonce index")
	}
	if mp.pendingCreditLocked(ws[0].Address()) != 2*DustThreshold {
		t.Fatalf("pending credit to the recipient is %d after the refused add, want both payments", mp.pendingCreditLocked(ws[0].Address()))
	}
}

// Selection mirrors the recipient's holding cap on an asset transfer; without
// it the transfer is selected and the candidate refused on apply.
func TestSelectRespectsTheRecipientHoldingCap(t *testing.T) {
	withUpgradeAt(t, UpgradeAssetOps, 0)
	withoutUpgrade(t, UpgradeAssetSupply) // an untracked asset: only holdings are capped
	bc, issuer, id := issuedChain(t)
	bob, _ := wallet.New()
	held := bc.Account(issuer.Address()).Assets[id]

	// Fill bob to the cap, then leave the issuer holding some again.
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{
		opTx(t, issuer, id, AssetOpMint, MaxAssetSupply-held, 1),
		assetTransferTx(t, issuer, bob.Address(), id, MaxAssetSupply, 2),
		opTx(t, issuer, id, AssetOpMint, 10, 3),
	}))
	over := assetTransferTx(t, issuer, bob.Address(), id, 10, 4)
	mp := poolHolding(t, bc, over)
	if sel := mp.Select(bc, 10); len(sel) != 0 {
		t.Fatalf("selected a transfer that takes the recipient past the cap")
	}
	if err := tryBlock(t, bc, issuer.Address(), over); err == nil {
		t.Fatal("fixture: the chain was meant to refuse this transfer")
	}
}

// stateLeaf joins its fields with '|' and ':' and no length prefixes, so over
// arbitrary maps it is not injective: one made-up "asset id" containing the
// delimiters writes the leaf of a different account. A proof or a snapshot
// could therefore carry an account the chain never held and still verify.
func TestForgedAccountBehindAValidLeafIsRefused(t *testing.T) {
	a, b := AssetID("issuer", "AAA", 0), AssetID("issuer", "BBB", 0)
	if a > b {
		a, b = b, a
	}
	real := Account{Balance: 5, Nonce: 1, Assets: map[string]uint64{a: 5, b: 7}}
	forged := Account{Balance: 5, Nonce: 1, Assets: map[string]uint64{a + ":5|" + b: 7}}
	if stateLeaf("addr", real) != stateLeaf("addr", forged) {
		t.Fatal("fixture: the two accounts were meant to share a leaf")
	}
	name := Account{Owner: "OWNERADDR", Expires: 100}
	unowned := Account{Assets: map[string]uint64{"owner:OWNERADDR|expires": 100}}
	if stateLeaf("k", name) != stateLeaf("k", unowned) {
		t.Fatal("fixture: the name record and the forgery were meant to share a leaf")
	}

	st := NewMemState()
	st.Put("addr", real)
	st.Put("other", Account{Balance: 9})
	tr := stateTrieOf(st)
	p, err := tr.Prove(trieKeyFor("addr"))
	if err != nil {
		t.Fatal(err)
	}
	if valid, present := VerifyAccountProofFor("addr", AccountProof{Found: true, Address: "addr", Account: real, Proof: p}, tr.Root()); !valid || !present {
		t.Fatal("the real account no longer verifies")
	}
	if valid, _ := VerifyAccountProofFor("addr", AccountProof{Found: true, Address: "addr", Account: forged, Proof: p}, tr.Root()); valid {
		t.Fatal("a forged account verified behind the real account's proof")
	}

	// Every id consensus derives is canonical; nothing else is.
	for _, id := range []string{AssetID("x", "GOLD", 3), NonFungibleAssetID("x", "ART", 1, strings.Repeat("ab", 32))} {
		if !isCanonicalAssetID(id) {
			t.Errorf("derived id %q is not accepted", id)
		}
	}
	for _, id := range []string{"", "tok", a + "0", strings.ToUpper(a), "xyz" + a[3:], a[:34] + "|", a[:34] + ":"} {
		if isCanonicalAssetID(id) {
			t.Errorf("%q is accepted as an asset id", id)
		}
	}
}

// The same forgery in a snapshot hashes to the header's state root, so it has
// to be refused by shape.
func TestSnapshotWithAForgedAccountIsRefused(t *testing.T) {
	bc, issuer, id := issuedChain(t)
	bob, _ := wallet.New()
	other := AssetID(issuer.Address(), "SILVER", 1)
	issue := Transaction{From: issuer.Address(), Fee: testFee, Nonce: 1, Issue: &AssetIssue{Ticker: "SILVER", Supply: 7}}
	if err := issue.Sign(issuer); err != nil {
		t.Fatal(err)
	}
	mustAdd(t, bc, mineOn(t, bc, issuer.Address(), []Transaction{issue}))
	_ = bob

	snap, ok := bc.SnapshotAt(bc.Height())
	if !ok {
		t.Fatal("no snapshot at the tip")
	}
	if err := VerifySnapshot(snap); err != nil {
		t.Fatalf("an honest snapshot: %v", err)
	}
	acc := snap.Accounts[issuer.Address()]
	lo, hi := id, other
	if lo > hi {
		lo, hi = hi, lo
	}
	forged := acc
	forged.Assets = map[string]uint64{lo + ":" + uitoa(acc.Assets[lo]) + "|" + hi: acc.Assets[hi]}
	snap.Accounts[issuer.Address()] = forged
	if stateRoot(memStateOf(snap.Accounts)) != snap.Header.StateRoot {
		t.Fatal("fixture: the forged account set was meant to keep the state root")
	}
	if err := VerifySnapshot(snap); err == nil {
		t.Fatal("a snapshot with a forged account verified")
	}
}

func uitoa(n uint64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// A chain seeded from a snapshot has no undo history at or below it. A reorg
// forking lower was "validated" on state that had not been rolled back and
// reported as an invalid block; it is a refusal, and must say so.
func TestReorgBelowTheSnapshotIsRefusedNotMisjudged(t *testing.T) {
	a, _ := wallet.New()
	b, _ := wallet.New()
	bc := NewBlockchain()
	for i := 0; i < 10; i++ {
		mustAdd(t, bc, mineOn(t, bc, a.Address(), nil))
	}
	alt := NewBlockchain()
	for i := 1; i <= 5; i++ {
		mustAdd(t, alt, bc.blocks[i])
	}
	for i := 0; i < 8; i++ {
		mustAdd(t, alt, mineOn(t, alt, b.Address(), nil))
	}

	booted := snapshotChainAt(t, bc, 7, true)
	for i := 8; i <= 10; i++ {
		mustAdd(t, booted, bc.blocks[i])
	}
	tip := booted.Tip().Hash
	adopted, _, err := booted.ReorgFrom(5, alt.blocks[6:])
	refused, ok := AsReorgRefused(err)
	if adopted || !ok {
		t.Fatalf("reorg below the snapshot: adopted=%v err=%v, want a ReorgRefusedError", adopted, err)
	}
	if refused.Reason() != "below_history" || refused.ForkHeight != 5 || refused.HistoryFloor != 7 {
		t.Fatalf("refusal = %+v (%s)", refused, refused.Reason())
	}
	if booted.Tip().Hash != tip {
		t.Fatal("the refused reorg moved the tip")
	}

	// A fork AT the snapshot height needs no history below it and still works.
	atSnap := NewBlockchain()
	for i := 1; i <= 7; i++ {
		mustAdd(t, atSnap, bc.blocks[i])
	}
	for i := 0; i < 5; i++ {
		mustAdd(t, atSnap, mineOn(t, atSnap, b.Address(), nil))
	}
	if adopted, _, err := booted.ReorgFrom(7, atSnap.blocks[8:]); err != nil || !adopted {
		t.Fatalf("reorg forking at the snapshot height: adopted=%v err=%v", adopted, err)
	}
}

// Above a snapshot the first filter header was folded from nothing, as if that
// block were genesis, so every header the node then served matched no other
// node's. It serves none until a verified chain is adopted.
func TestFilterHeadersAboveASnapshotAreNotInvented(t *testing.T) {
	a, _ := wallet.New()
	bc := NewBlockchain()
	for i := 0; i < 10; i++ {
		mustAdd(t, bc, mineOn(t, bc, a.Address(), nil))
	}
	booted := snapshotChainAt(t, bc, 5, true)
	for i := 6; i <= 10; i++ {
		mustAdd(t, booted, bc.blocks[i])
	}
	want := bc.FilterHeadersFrom(6, 5)
	for i, got := range booted.FilterHeadersFrom(6, 5) {
		if got != want[i] {
			t.Fatalf("height %d: the snapshot-seeded node serves filter header %.12s, a full node %.12s", 6+i, got, want[i])
		}
	}
	if base := booted.FilterHeaderBase(); base != booted.Height()+1 {
		t.Fatalf("filter header base = %d on a chain at %d, want one past the tip", base, booted.Height())
	}

	// Once the real chain is adopted the node serves it, and extends it.
	if err := booted.AdoptFilterHeaders(bc.FilterHeadersFrom(0, 100)); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	next := mineOn(t, bc, a.Address(), nil)
	mustAdd(t, bc, next)
	mustAdd(t, booted, next)
	full, seeded := bc.FilterHeadersFrom(0, 100), booted.FilterHeadersFrom(0, 100)
	if len(seeded) != len(full) || seeded[len(seeded)-1] != full[len(full)-1] {
		t.Fatalf("after adopting, the seeded node serves %d headers ending %.12s; a full node %d ending %.12s",
			len(seeded), seeded[len(seeded)-1], len(full), full[len(full)-1])
	}
}

// The merkle root does not pin the transaction list: repeating the last
// transaction of an odd layer leaves the root unchanged. Such a body carries a
// real block's header and proof of work and must not count as self-valid.
func TestMerkleMutatedBlockIsNotSelfValid(t *testing.T) {
	bc := NewBlockchain()
	miner, _ := wallet.New()
	bob, _ := wallet.New()
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), nil))
	matureCoinbase(t, bc)
	real := mineOn(t, bc, miner.Address(), []Transaction{
		signedTx(t, miner, bob.Address(), Coin, testFee, 0),
		signedTx(t, miner, bob.Address(), Coin, testFee, 1),
	})
	if len(real.Transactions) != 3 {
		t.Fatalf("fixture: want an odd transaction count, got %d", len(real.Transactions))
	}
	if err := real.SelfValid(); err != nil {
		t.Fatalf("the real block: %v", err)
	}
	mutated := real
	mutated.Transactions = append(append([]Transaction(nil), real.Transactions...), real.Transactions[2])
	if MerkleRoot(mutated.Transactions) != real.MerkleRoot {
		t.Fatal("fixture: the mutated body was meant to keep the merkle root")
	}
	if !HasDuplicateTxs(mutated.Transactions) || HasDuplicateTxs(real.Transactions) {
		t.Fatal("HasDuplicateTxs does not tell the two bodies apart")
	}
	if err := mutated.SelfValid(); err == nil {
		t.Fatal("a merkle-mutated copy of a real block is self-valid")
	}
	if err := bc.AddBlock(mutated); err == nil {
		t.Fatal("the chain accepted the mutated body")
	}
	var rej *TxRejection
	_ = errors.As(bc.AddBlock(real), &rej)
	if bc.Tip().Hash != real.Hash {
		t.Fatal("the real block no longer connects")
	}
}
