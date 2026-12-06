package core

import "sort"

// PendingView is one address's position in the mempool: what its queued
// transactions will take from it, what queued transactions will pay it, and
// what that leaves.
//
// A wallet, an explorer or an RPC that shows only the CONFIRMED balance tells a
// user they can spend coin that a queued payment — or a fee they agreed to
// sponsor — has already promised elsewhere, and hides coin that is on its way
// in. Both mislead, and the second is what makes spending an unconfirmed
// receipt (package relay, package.go) look impossible from the outside.
//
// Every amount is in base units. Sums saturate rather than wrap.
type PendingView struct {
	Address string `json:"address"`
	// Confirmed is the account's balance at the tip; Spendable is the part of
	// it a transaction in the next block may spend (immature coinbase excluded).
	// Both are zero on a pool with no bound chain.
	Confirmed uint64 `json:"confirmed"`
	Spendable uint64 `json:"spendable"`
	// ConfirmedNonce is the account's nonce at the tip, and NextNonce the
	// first nonce not already taken by its contiguous queued run — the nonce a
	// wallet should sign its next transaction with.
	ConfirmedNonce uint64 `json:"confirmed_nonce"`
	NextNonce      uint64 `json:"next_nonce"`
	// Queued is how many of the address's own transactions are pending, and
	// Txs their hashes in nonce order.
	Queued int      `json:"queued"`
	Txs    []string `json:"txs,omitempty"`
	// PendingDebit is the coin the address's own queued transactions take from
	// it (amounts plus any fee it pays itself).
	PendingDebit uint64 `json:"pending_debit"`
	// SponsoredFees is the fee total this address has agreed to pay for OTHER
	// senders' queued transactions (fee sponsorship).
	SponsoredFees uint64 `json:"sponsored_fees"`
	// PendingCredit is the coin queued transactions from other senders pay
	// this address.
	PendingCredit uint64 `json:"pending_credit"`
	// Projected is Spendable + PendingCredit − PendingDebit − SponsoredFees,
	// floored at zero: what the address could spend once everything queued is
	// mined.
	Projected uint64 `json:"projected"`
}

// PendingView reports addr's pending debits (including sponsored fees) and
// credits as the pool holds them right now. It takes the mempool lock and, when
// a chain is bound, reads it under that lock — the documented order (mempool
// before chain, see Mempool).
func (m *Mempool) PendingView(addr string) PendingView {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := PendingView{Address: addr}
	if m.accounts != nil {
		acc := m.accounts.Account(addr)
		v.Confirmed = acc.Balance
		v.ConfirmedNonce = acc.Nonce
		v.Spendable = m.accounts.SpendableBalance(addr)
	}
	byNonce := m.bySender[addr]
	nonces := make([]uint64, 0, len(byNonce))
	for n := range byNonce {
		nonces = append(nonces, n)
	}
	sort.Slice(nonces, func(i, j int) bool { return nonces[i] < nonces[j] })
	v.NextNonce = v.ConfirmedNonce
	for _, n := range nonces {
		h := byNonce[n]
		v.Txs = append(v.Txs, h)
		v.PendingDebit = addSat(v.PendingDebit, txCoinCost(m.txs[h]))
		if n == v.NextNonce {
			v.NextNonce++
		}
	}
	v.Queued = len(nonces)
	v.SponsoredFees = m.sponsored[addr]
	v.PendingCredit = m.pendingCreditLocked(addr)

	in := addSat(v.Spendable, v.PendingCredit)
	out := addSat(v.PendingDebit, v.SponsoredFees)
	if in > out {
		v.Projected = in - out
	}
	return v
}
