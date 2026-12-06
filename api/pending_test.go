package api_test

import (
	"net/http"
	"testing"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// /pending/{address} reports a queued payment from both sides: a debit for the
// sender (with its next nonce moved past it) and a credit for the recipient.
func TestPendingViewEndpoint(t *testing.T) {
	srv, _, mp, w := spendableServer(t)
	bob, _ := wallet.New()
	tx := signedPayment(t, w, bob.Address(), 0)
	if _, err := mp.Add(tx); err != nil {
		t.Fatal(err)
	}

	from := getObj(t, srv.URL+"/pending/"+w.Address())
	if got := uint64(from["pending_debit"].(float64)); got != tx.Amount+tx.Fee {
		t.Errorf("sender pending_debit = %d, want %d", got, tx.Amount+tx.Fee)
	}
	if got := uint64(from["next_nonce"].(float64)); got != 1 {
		t.Errorf("sender next_nonce = %d, want 1", got)
	}
	to := getObj(t, srv.URL+"/pending/"+bob.Address())
	if got := uint64(to["pending_credit"].(float64)); got != core.Coin {
		t.Errorf("recipient pending_credit = %d, want %d", got, core.Coin)
	}
	if c := statusOf(t, srv.URL+"/pending/"); c != http.StatusBadRequest {
		t.Errorf("empty address: status %d, want 400", c)
	}
}

// /health carries the disk-state flush status so a supervisor sees failures.
func TestHealthReportsStateFlush(t *testing.T) {
	srv, _, _, _ := spendableServer(t)
	h := getObj(t, srv.URL+"/health")
	if _, ok := h["state_flush"].(map[string]any); !ok {
		t.Fatalf("health is missing state_flush: %v", h)
	}
}
