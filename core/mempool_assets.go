package core

import (
	"fmt"
	"sort"
)

// Asset feasibility at admission.
//
// The pool's rule is that it holds only work that could plausibly be mined
// (see Mempool, admissibleLocked). For coin that has always been enforced: a
// sender's queued run must be affordable. For assets it was not — a transfer of
// an asset the sender does not hold, a burn above the holding, a mint past the
// cap or a seal of an asset with no supply record was admitted like any other
// transaction. Selection then skipped it every block (see affordable in
// selectLocked), Reconcile kept it, and it never paid its fee: a slot, a nonce
// and a place in the eviction order held for nothing, for as long as the sender
// liked.
//
// assetRun closes that by walking a sender's queue in nonce order with the same
// predicates selection uses, starting from the confirmed holdings. It is
// deliberately generous wherever the pool cannot know better: it counts units
// other queued transactions would pay this sender (the asset analogue of
// pendingCredit), and it does not apply the recipient's holding cap, which
// depends on accounts this sender does not control. Selection and block
// application still decide what is mined; this only refuses what neither could
// ever accept as the pool stands.

// assetRun is the simulated asset position of one sender along its queue.
type assetRun struct {
	m      *Mempool
	sender string
	loaded bool
	// held is the most the sender could hold at this point of the run: its
	// confirmed units plus everything other queued transactions would pay in.
	// own is the least: the same without the incoming units. Spending is judged
	// against held and caps against own, so each errs toward admitting.
	held map[string]uint64
	own  map[string]uint64
	// supply is the committed record of each asset the run has touched, as the
	// run changes it; tracked says whether there is one.
	supply  map[string]Account
	tracked map[string]bool
	// queued marks records that exist only because an issuance earlier in the
	// run would create them. Whether it will depends on UpgradeAssetSupply
	// being active when it is mined, so such a record is enough to allow a
	// seal but is never used to refuse a mint.
	queued map[string]bool
}

// newAssetRun starts a run for sender. Nothing is read until the first asset
// transaction, so a sender that only moves coin costs nothing here. m.mu held.
func (m *Mempool) newAssetRun(sender string) *assetRun {
	return &assetRun{m: m, sender: sender}
}

// load reads the confirmed holdings and adds what other senders' queued
// transfers would pay in. m.mu held.
func (r *assetRun) load() {
	if r.loaded {
		return
	}
	r.loaded = true
	r.held = map[string]uint64{}
	r.own = map[string]uint64{}
	r.supply = map[string]Account{}
	r.tracked = map[string]bool{}
	r.queued = map[string]bool{}
	if r.m.accounts == nil {
		return
	}
	for id, n := range r.m.accounts.Account(r.sender).Assets {
		r.held[id] = n
		r.own[id] = n
	}
	for _, tx := range r.m.txs {
		if tx.IsAssetTransfer() && tx.To == r.sender && tx.From != r.sender {
			r.held[tx.AssetID] = addSat(r.held[tx.AssetID], tx.Amount)
		}
	}
}

// supplyOf is the committed supply record of an asset, as the run sees it.
func (r *assetRun) supplyOf(id string) (Account, bool) {
	if rec, ok := r.supply[id]; ok {
		return rec, r.tracked[id]
	}
	rec := r.m.accounts.Account(assetSupplyKey(id))
	r.supply[id], r.tracked[id] = rec, !rec.isEmpty()
	return rec, r.tracked[id]
}

// debitOwn takes n units off the sender's own holding, stopping at zero (the
// rest came out of units still on their way in).
func (r *assetRun) debitOwn(id string, n uint64) {
	if r.own[id] <= n {
		delete(r.own, id)
		return
	}
	r.own[id] -= n
}

// assetFeasibleLocked reports whether tx could be mined given the sender's
// asset position after everything queued ahead of it. replacing is the hash of
// the queued transaction tx would displace, or "". Only tx itself is judged:
// an entry behind it that a replacement strands is Reconcile's to drop.
// m.mu held.
func (m *Mempool) assetFeasibleLocked(tx Transaction, replacing string) error {
	if m.accounts == nil || tx.IsNameOp() || !(tx.IsIssue() || tx.IsAssetOp() || tx.IsAssetTransfer()) {
		return nil
	}
	var ahead []Transaction
	for _, h := range m.bySender[tx.From] {
		if q := m.txs[h]; h != replacing && q.Nonce < tx.Nonce {
			ahead = append(ahead, q)
		}
	}
	sort.Slice(ahead, func(i, j int) bool { return ahead[i].Nonce < ahead[j].Nonce })
	run := m.newAssetRun(tx.From)
	for _, q := range ahead {
		_ = run.step(q) // an infeasible predecessor is not applied, and not this transaction's fault
	}
	if err := run.step(tx); err != nil {
		return fmt.Errorf("transaction can never be mined: %w", err)
	}
	return nil
}

// step applies tx to the run, or reports why no block could carry it given
// everything before it in the queue. A transaction that touches no asset always
// passes. m.mu held.
func (r *assetRun) step(tx Transaction) error {
	if r.m.accounts == nil || tx.IsNameOp() || !(tx.IsIssue() || tx.IsAssetOp() || tx.IsAssetTransfer()) {
		return nil
	}
	r.load()
	switch {
	case tx.IsIssue():
		id := IssuedAssetID(tx.From, tx.Nonce, tx.Issue)
		r.held[id] = addSat(r.held[id], tx.Issue.Supply)
		r.own[id] = addSat(r.own[id], tx.Issue.Supply)
		// The issuance creates the record once UpgradeAssetSupply is active. If
		// it is not, a later seal is refused by the height rule instead.
		r.supply[id] = Account{Owner: tx.From, Supply: tx.Issue.Supply, Fixed: tx.Issue.IsNonFungible() || tx.Issue.Fixed}
		r.tracked[id], r.queued[id] = true, true
	case tx.IsAssetOp():
		id := tx.AssetID
		held := r.held[id]
		rec, tracked := r.supplyOf(id)
		switch tx.AssetOp.Op {
		case AssetOpMint:
			if tracked && rec.Fixed {
				return fmt.Errorf("asset %s has a fixed supply: it cannot be minted", id)
			}
			if tracked && !r.queued[id] && (rec.Supply+tx.AssetOp.Amount < rec.Supply || rec.Supply+tx.AssetOp.Amount > MaxAssetSupply) {
				return fmt.Errorf("minting %d would take asset %s's total supply past the %d cap", tx.AssetOp.Amount, id, MaxAssetSupply)
			}
			// The holding cap is judged on the sender's own units only: units
			// still on their way in may never arrive, and counting them here
			// could refuse a mint that is perfectly mineable.
			own := r.own[id]
			if own+tx.AssetOp.Amount < own || own+tx.AssetOp.Amount > MaxAssetSupply {
				return fmt.Errorf("minting %d would take the holding of asset %s past the %d cap", tx.AssetOp.Amount, id, MaxAssetSupply)
			}
			r.held[id] = addSat(held, tx.AssetOp.Amount)
			r.own[id] = own + tx.AssetOp.Amount
			rec.Supply += tx.AssetOp.Amount
		case AssetOpBurn:
			if held < tx.AssetOp.Amount {
				return fmt.Errorf("cannot burn %d of asset %s: the sender would hold %d", tx.AssetOp.Amount, id, held)
			}
			r.held[id] = held - tx.AssetOp.Amount
			r.debitOwn(id, tx.AssetOp.Amount)
			if rec.Supply >= tx.AssetOp.Amount {
				rec.Supply -= tx.AssetOp.Amount
			}
		case AssetOpSeal:
			if !tracked {
				return fmt.Errorf("asset %s has no committed supply record, so it cannot be sealed", id)
			}
			if rec.Fixed {
				return fmt.Errorf("asset %s is already fixed", id)
			}
			rec.Fixed = true
		default:
			return fmt.Errorf("unknown asset operation %q", tx.AssetOp.Op)
		}
		if tracked {
			r.supply[id] = rec
		}
	case tx.IsAssetTransfer():
		held := r.held[tx.AssetID]
		if held < tx.Amount {
			return fmt.Errorf("sender would hold %d of asset %s, not the %d this transfers", held, tx.AssetID, tx.Amount)
		}
		if tx.To != tx.From {
			r.held[tx.AssetID] = held - tx.Amount
			r.debitOwn(tx.AssetID, tx.Amount)
		}
	}
	return nil
}
