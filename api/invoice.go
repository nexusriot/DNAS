package api

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// Payment requests served by the node: POST /invoice, GET /invoice/{id}, and a
// `paid` event on /events when one settles.
//
// `dnas invoice` already does this from the command line, verifying against a
// PoW chain as a light client. This is the version for a shop's backend that
// trusts its own node: create a request, hand the payer its dnas: URI, and wait
// for the `paid` event instead of polling. The node watches each block it
// connects for a coin transfer to the invoice's address of at least its amount,
// at or above the height the invoice was created at.
//
// The same limitation as the CLI applies and is stated in the response: an
// address can be paid more than once, so two pending invoices for one address
// can only be told apart if the payer keeps the reference in the memo (a memo
// match is preferred), or by amount. A fresh address per invoice (pass
// "address") removes the ambiguity. Invoices live in memory; a restart forgets
// pending ones, and "paid" means included in a block — read `confirmations`
// before shipping anything that matters.

const (
	maxPendingInvoices = 10000
	maxInvoiceMemo     = 200
)

// InvoiceRequest is POST /invoice.
type InvoiceRequest struct {
	Amount  uint64 `json:"amount"`            // base units
	Address string `json:"address,omitempty"` // default: the node's wallet
	Memo    string `json:"memo,omitempty"`
	// ExpiresIn is how many blocks the invoice stays payable (0 = no expiry).
	ExpiresIn uint64 `json:"expires_in,omitempty"`
}

// Invoice is one payment request and where it stands.
type Invoice struct {
	ID            string `json:"id"`
	Address       string `json:"address"`
	Amount        uint64 `json:"amount"`
	AmountFmt     string `json:"amount_fmt"`
	Memo          string `json:"memo,omitempty"`
	Reference     string `json:"reference"`
	URI           string `json:"uri"`
	FromHeight    uint64 `json:"from_height"`
	ExpiresHeight uint64 `json:"expires_height,omitempty"`
	Created       string `json:"created"`
	Status        string `json:"status"` // pending | paid | expired
	PaidTx        string `json:"paid_tx,omitempty"`
	PaidHeight    uint64 `json:"paid_height,omitempty"`
	PaidAmount    uint64 `json:"paid_amount,omitempty"`
	Confirmations uint64 `json:"confirmations,omitempty"`

	seq uint64 // creation order, for picking the oldest of several matches
}

type invoiceBook struct {
	mu       sync.Mutex
	byID     map[string]*Invoice
	nextSeq  uint64
	scanned  uint64          // highest height already scanned for payments
	usedTxs  map[string]bool // a transaction settles at most one invoice
	settleMu sync.Mutex      // one settle pass at a time
}

func newInvoiceBook() *invoiceBook {
	return &invoiceBook{byID: map[string]*Invoice{}, usedTxs: map[string]bool{}}
}

func newInvoiceID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// createInvoice handles POST /invoice.
func (s *Server) createInvoice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST only")
		return
	}
	var req InvoiceRequest
	if err := decodeBody(w, r, maxControlBody, &req); err != nil {
		return
	}
	if req.Amount == 0 {
		writeErr(w, http.StatusBadRequest, "amount must be positive (base units)")
		return
	}
	if len(req.Memo) > maxInvoiceMemo {
		writeErr(w, http.StatusBadRequest, "memo too long")
		return
	}
	addr := req.Address
	if addr == "" {
		wal := s.node.Wallet()
		if wal == nil {
			writeErr(w, http.StatusBadRequest, "address required (node has no wallet)")
			return
		}
		addr = wal.Address()
	}
	canonical, err := wallet.NormalizeAddress(addr)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid address: "+err.Error())
		return
	}
	// Bring the scan up to the tip first, so the new invoice (which only counts
	// blocks above it) starts from a cursor that has not skipped anything.
	s.settleInvoices()
	height := s.node.Chain().Height()
	inv := &Invoice{
		ID: newInvoiceID(), Address: canonical, Amount: req.Amount,
		AmountFmt: core.FormatAmount(req.Amount), Memo: req.Memo,
		FromHeight: height + 1, Created: time.Now().UTC().Format(time.RFC3339), Status: "pending",
	}
	inv.Reference = inv.ID[:12]
	if req.ExpiresIn > 0 {
		inv.ExpiresHeight = height + req.ExpiresIn
	}
	inv.URI = core.BuildPaymentURI(inv.Address, inv.Amount, inv.Memo, inv.Reference)

	b := s.invoices
	b.mu.Lock()
	pending := 0
	for _, x := range b.byID {
		if x.Status == "pending" {
			pending++
		}
	}
	if pending >= maxPendingInvoices {
		b.mu.Unlock()
		writeErr(w, http.StatusServiceUnavailable, "too many pending invoices")
		return
	}
	b.nextSeq++
	inv.seq = b.nextSeq
	b.byID[inv.ID] = inv
	out := *inv
	b.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

// getInvoice handles GET /invoice/{id}.
func (s *Server) getInvoice(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/invoice/")
	s.settleInvoices() // cheap when nothing new has been connected
	b := s.invoices
	b.mu.Lock()
	inv, ok := b.byID[id]
	var out Invoice
	if ok {
		out = *inv
	}
	b.mu.Unlock()
	if !ok {
		writeErr(w, http.StatusNotFound, "no such invoice")
		return
	}
	if out.Status == "paid" {
		if tip := s.node.Chain().Height(); tip >= out.PaidHeight {
			out.Confirmations = tip - out.PaidHeight + 1
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// paidTo is what one transaction pays one address, in coin.
func paidTo(tx core.Transaction, addr string) uint64 {
	if tx.AssetID != "" || tx.Issue != nil || tx.From == core.CoinbaseSender {
		return 0
	}
	if len(tx.Outputs) > 0 {
		var sum uint64
		for _, o := range tx.Outputs {
			if o.To == addr {
				sum += o.Amount
			}
		}
		return sum
	}
	if tx.To == addr {
		return tx.Amount
	}
	return 0
}

// settleInvoices scans blocks connected since the last pass and settles the
// invoices they pay, publishing a `paid` event for each.
func (s *Server) settleInvoices() {
	b := s.invoices
	b.settleMu.Lock()
	defer b.settleMu.Unlock()

	tip := s.node.Chain().Height()
	b.mu.Lock()
	from := b.scanned + 1
	anyPending := false
	for _, inv := range b.byID {
		if inv.Status == "pending" {
			anyPending = true
			break
		}
	}
	if !anyPending || from > tip {
		if b.scanned < tip && !anyPending {
			b.scanned = tip
		}
		b.mu.Unlock()
		return
	}
	b.mu.Unlock()

	for from <= tip {
		blocks := s.node.Chain().BlocksRange(from, tip, maxPageLimit)
		if len(blocks) == 0 {
			break
		}
		for _, blk := range blocks {
			s.settleBlock(blk)
			from = blk.Index + 1
		}
	}
	b.mu.Lock()
	if from-1 > b.scanned {
		b.scanned = from - 1
	}
	b.mu.Unlock()
}

// settleBlock matches one block's payments against the pending invoices.
func (s *Server) settleBlock(blk core.Block) {
	b := s.invoices
	var settled []Invoice
	b.mu.Lock()
	for _, tx := range blk.Transactions {
		h := tx.Hash()
		if b.usedTxs[h] {
			continue
		}
		// Prefer an invoice whose reference the payer kept in the memo; fall
		// back to the oldest pending invoice the transaction covers.
		var pick *Invoice
		for _, inv := range b.byID {
			if inv.Status != "pending" || blk.Index < inv.FromHeight {
				continue
			}
			if inv.ExpiresHeight != 0 && blk.Index > inv.ExpiresHeight {
				continue
			}
			if paidTo(tx, inv.Address) < inv.Amount {
				continue
			}
			if tx.Memo != "" && strings.Contains(tx.Memo, inv.Reference) {
				pick = inv
				break
			}
			if pick == nil || inv.seq < pick.seq {
				pick = inv
			}
		}
		if pick == nil {
			continue
		}
		pick.Status, pick.PaidTx, pick.PaidHeight = "paid", h, blk.Index
		pick.PaidAmount = paidTo(tx, pick.Address)
		b.usedTxs[h] = true
		settled = append(settled, *pick)
	}
	for _, inv := range b.byID {
		if inv.Status == "pending" && inv.ExpiresHeight != 0 && blk.Index > inv.ExpiresHeight {
			inv.Status = "expired"
		}
	}
	b.mu.Unlock()
	for _, inv := range settled {
		inv.Confirmations = 1
		s.hub.publish("paid", inv, inv.Address)
	}
}
