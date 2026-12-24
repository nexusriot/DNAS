package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/api"
	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// rivalOf builds a second chain sharing blocks 1..upTo with chain, to mine a
// competing branch on.
func rivalOf(t *testing.T, chain *core.Blockchain, upTo uint64) *core.Blockchain {
	t.Helper()
	rival := core.NewBlockchain()
	for h := uint64(1); h <= upTo; h++ {
		b, ok := chain.BlockAt(h)
		if !ok {
			t.Fatalf("no block at %d", h)
		}
		if err := rival.AddBlock(b); err != nil {
			t.Fatalf("rival add %d: %v", h, err)
		}
	}
	return rival
}

// reorgOnto switches chain to rival's blocks above fork.
func reorgOnto(t *testing.T, chain, rival *core.Blockchain, fork uint64) {
	t.Helper()
	suffix := rival.BlocksRange(fork+1, rival.Height(), 1000)
	ok, _, err := chain.ReorgFrom(fork, suffix)
	if err != nil || !ok {
		t.Fatalf("reorg not adopted: ok=%v err=%v", ok, err)
	}
	if chain.Tip().Hash != rival.Tip().Hash {
		t.Fatal("chain did not move to the rival tip")
	}
}

// The invoice scan only ever moved forward. After a reorg that was wrong in both
// directions: a payment that arrived in a replacement block at or below the
// cursor was never seen, and an invoice paid in a block that was replaced stayed
// "paid" with a confirmation count that kept growing.
func TestInvoicesFollowAReorg(t *testing.T) {
	srv, chain, _ := regtestServer(t)
	shop, _ := wallet.New()
	sink, _ := wallet.New()
	inv, code := postObj(t, srv.URL+"/invoice", map[string]any{"amount": 3 * core.Coin, "address": shop.Address()})
	if code != http.StatusOK {
		t.Fatalf("create invoice = %d %v", code, inv)
	}
	id := inv["id"].(string)
	fork := chain.Height()

	// The payment is signed and pending, but the block the node connects next
	// does not carry it.
	if m, code := postObj(t, srv.URL+"/send", map[string]any{"to": shop.Address(), "amount": 3 * core.Coin, "fee": 1_000_000}); code != http.StatusOK {
		t.Fatalf("send: %d %v", code, m)
	}
	var pool []core.Transaction
	resp, err := http.Get(srv.URL + "/mempool")
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&pool)
	resp.Body.Close()
	if len(pool) != 1 {
		t.Fatalf("mempool holds %d transactions, want the payment", len(pool))
	}
	pay := pool[0]

	paying := rivalOf(t, chain, fork) // a branch whose first block carries the payment
	mineOnto(t, paying, sink.Address(), []core.Transaction{pay})
	mineOnto(t, paying, sink.Address(), nil)
	empty := rivalOf(t, chain, fork) // and a longer one that never does
	for i := 0; i < 3; i++ {
		mineOnto(t, empty, sink.Address(), nil)
	}

	mineOnto(t, chain, sink.Address(), nil)
	if got := getObj(t, srv.URL+"/invoice/"+id); got["status"] != "pending" {
		t.Fatalf("before any payment confirmed, status = %v", got["status"])
	}

	// The scanned block is replaced by one that pays the invoice.
	reorgOnto(t, chain, paying, fork)
	got := getObj(t, srv.URL+"/invoice/"+id)
	if got["status"] != "paid" || got["paid_tx"] != pay.Hash() || got["paid_height"].(float64) != float64(fork+1) {
		t.Fatalf("a payment in a replacement block was missed: %v", got)
	}
	if c := got["confirmations"].(float64); c != 2 {
		t.Fatalf("confirmations = %v, want 2", c)
	}

	// And then that block is itself replaced by a branch without the payment.
	reorgOnto(t, chain, empty, fork)
	got = getObj(t, srv.URL+"/invoice/"+id)
	if got["status"] != "pending" {
		t.Fatalf("an invoice whose payment was reorged out still reads %v: %v", got["status"], got)
	}
	if _, has := got["paid_tx"]; has {
		t.Fatalf("a pending invoice still names a paying transaction: %v", got)
	}

	// The same transaction can settle it again once it is really mined.
	mineOnto(t, chain, sink.Address(), []core.Transaction{pay})
	got = getObj(t, srv.URL+"/invoice/"+id)
	if got["status"] != "paid" || got["paid_height"].(float64) != float64(chain.Height()) {
		t.Fatalf("re-mined payment did not settle the invoice: %v", got)
	}
}

// One POST /rpc cost one token whatever it carried, so a batch was a way to buy
// twenty whole-ledger reads for the price of a cheap one.
func TestRPCBatchPaysTheCostOfEachCall(t *testing.T) {
	srv, _, _ := testServerWith(t, func(s *api.Server) { s.SetRateLimit(0.001, 60) })
	call := `{"jsonrpc":"2.0","method":"get_snapshot_height","params":{"height":0},"id":%d}`
	v, code := rpc(t, srv.URL, "["+fmt.Sprintf(call, 1)+","+fmt.Sprintf(call, 2)+","+fmt.Sprintf(call, 3)+"]", nil)
	if code != http.StatusOK {
		t.Fatalf("batch = %d", code)
	}
	limited := 0
	for _, r := range v.([]any) {
		e, _ := r.(map[string]any)["error"].(map[string]any)
		if e == nil {
			continue
		}
		if data, _ := e["data"].(map[string]any); data != nil && data["status"] == float64(http.StatusTooManyRequests) {
			limited++
		}
	}
	// 60 tokens: one for the POST, 30 for the first snapshot, and no second.
	if limited != 2 {
		t.Fatalf("%d of 3 snapshot calls were rate limited, want 2: %v", limited, v)
	}
	if code := statusOf(t, srv.URL+"/snapshot/0"); code != http.StatusTooManyRequests {
		t.Fatalf("a snapshot after the batch answered %d, want 429", code)
	}
}

// Concurrent retries of one Idempotency-Key read the stored answer while the
// first request was still writing it. Run under -race this failed outright; in
// a plain run a retry could replay status 0.
func TestIdempotentRetriesRaceCleanly(t *testing.T) {
	srv, _, _ := regtestServer(t)
	bob, _ := wallet.New()
	body := map[string]any{"to": bob.Address(), "amount": core.Coin}
	var wg sync.WaitGroup
	codes := make([]int, 12)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, codes[i], _ = postWithKey(t, srv.URL+"/send", "race-1", body)
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			ok++
		case http.StatusConflict:
		default:
			t.Fatalf("a concurrent retry answered %d, want 200 or 409 (all: %v)", c, codes)
		}
	}
	if ok == 0 {
		t.Fatalf("no request succeeded: %v", codes)
	}
	if n := len(getArr(t, srv.URL+"/mempool")); n != 1 {
		t.Fatalf("mempool holds %d transactions after concurrent retries, want 1", n)
	}
}

// from is a uint64 on the wire; converted to int before the bounds check it
// wrapped negative and indexed out of range.
func TestSeriesFromBeyondIntRangeIsEmptyNotAPanic(t *testing.T) {
	srv, chain, _ := testServer(t)
	if pts := chain.Series(math.MaxUint64, 10); len(pts) != 0 {
		t.Fatalf("Series(MaxUint64) returned %d points", len(pts))
	}
	if pts := chain.Series(1<<63, 10); len(pts) != 0 {
		t.Fatalf("Series(1<<63) returned %d points", len(pts))
	}
	resp, err := http.Get(srv.URL + "/series?from=18446744073709551615")
	if err != nil {
		t.Fatalf("GET /series with a huge from: %v (the handler panicked)", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/series with a huge from = %d, want 200", resp.StatusCode)
	}
}

// The stats window is work the caller chooses, so it is capped.
func TestChainStatsWindowIsCapped(t *testing.T) {
	srv, chain, _ := testServer(t)
	got := getObj(t, srv.URL+"/chainstats?window=2000000000")
	if w := got["window"].(float64); w > core.MaxStatsWindow || w != float64(chain.Len()) {
		t.Fatalf("window = %v on a chain of %d blocks", w, chain.Len())
	}
	if st := chain.Stats(math.MaxInt); st.Window > core.MaxStatsWindow {
		t.Fatalf("Stats summarized %d blocks, more than the cap", st.Window)
	}
}

// Event ids restart with the node. A client resuming from an id this run has
// not reached yet used to get silence until the ids caught up.
func TestEventsResumeFromAFutureIDReportsAGap(t *testing.T) {
	srv, _, _ := regtestServer(t)
	evs := readEvents(t, srv.URL+"/events", map[string]string{"Last-Event-ID": "5000"}, 5, 3*time.Second)
	if len(evs) != 5 || evs[0].event != "gap" {
		t.Fatalf("resume from a future id = %+v, want a gap then the ring replayed", evs)
	}
	if evs[1].event != "block" || evs[1].id != "1" || evs[4].id != "4" {
		t.Fatalf("after the gap got %+v, want blocks 1..4", evs[1:])
	}
}

// The explorer renders strings from the chain, so its response carries the
// headers that bound what an injected script could do.
func TestExplorerCarriesSecurityHeaders(t *testing.T) {
	srv, _, _ := testServer(t)
	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "connect-src 'self'", "frame-ancestors 'none'", "base-uri 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("explorer CSP %q lacks %q", csp, want)
		}
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("explorer headers = %v", resp.Header)
	}
}
