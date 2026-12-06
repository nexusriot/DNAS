package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/api"
	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/node"
	"github.com/nexusriot/DNAS/wallet"
)

// regtestServer is a regtest node (so /generate mines on demand, through the
// node, which is what publishes events) with its wallet funded and matured.
func regtestServer(t *testing.T) (*httptest.Server, *core.Blockchain, *wallet.Wallet) {
	t.Helper()
	w, _ := wallet.New()
	chain := core.NewBlockchain()
	n := node.New(node.Config{ListenAddr: ":0", Regtest: true}, chain, core.NewMempool(), w)
	srv := httptest.NewServer(api.New(n).Handler())
	t.Cleanup(srv.Close)
	if _, code := postObj(t, srv.URL+"/generate", map[string]any{"n": core.CoinbaseMaturity + 1}); code != http.StatusOK {
		t.Fatalf("generate: %d", code)
	}
	return srv, chain, w
}

type sse struct {
	id, event, data string
}

// readEvents opens /events at path and collects events until want of them
// arrived or the deadline passed.
func readEvents(t *testing.T, url string, hdr map[string]string, want int, within time.Duration) []sse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s = %d: %s", url, resp.StatusCode, b)
	}
	var out []sse
	var cur sse
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "id: "):
			cur.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			cur.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			cur.data = strings.TrimPrefix(line, "data: ")
		case line == "" && cur.event != "":
			out = append(out, cur)
			cur = sse{}
			if len(out) >= want {
				return out
			}
		}
	}
	return out
}

func TestEventsReplayWithIDsAndFilters(t *testing.T) {
	srv, _, _ := regtestServer(t)
	// The four blocks mined above are ids 1..4; a client asking from the start
	// is replayed them, in order, each with its id.
	evs := readEvents(t, srv.URL+"/events?since=0", nil, 4, 3*time.Second)
	if len(evs) != 4 {
		t.Fatalf("replayed %d events, want 4: %+v", len(evs), evs)
	}
	for i, e := range evs {
		if e.event != "block" || e.id != fmt.Sprint(i+1) {
			t.Fatalf("event %d = %+v, want block with id %d", i, e, i+1)
		}
	}
	// Last-Event-ID resumes after the given id.
	evs = readEvents(t, srv.URL+"/events", map[string]string{"Last-Event-ID": "2"}, 2, 3*time.Second)
	if len(evs) != 2 || evs[0].id != "3" {
		t.Fatalf("resume after 2 = %+v, want ids 3,4", evs)
	}

	// A payment is a tx event touching both parties: an address filter for the
	// recipient sees it, and a type filter for blocks does not.
	bob, _ := wallet.New()
	if m, code := postObj(t, srv.URL+"/send", map[string]any{"to": bob.Address(), "amount": core.Coin}); code != http.StatusOK {
		t.Fatalf("send: %d %v", code, m)
	}
	evs = readEvents(t, srv.URL+"/events?since=0&address="+bob.Address(), nil, 1, 3*time.Second)
	if len(evs) != 1 || evs[0].event != "tx" || !strings.Contains(evs[0].data, bob.Address()) {
		t.Fatalf("address-filtered stream = %+v, want the one tx to bob", evs)
	}
	evs = readEvents(t, srv.URL+"/events?since=0&type=tx", nil, 1, 3*time.Second)
	if len(evs) != 1 || evs[0].event != "tx" {
		t.Fatalf("type-filtered stream = %+v, want only the tx", evs)
	}
	if code := request(t, "GET", srv.URL+"/events?address=nonsense", "", nil); code != http.StatusBadRequest {
		t.Fatalf("a bad address filter = %d, want 400", code)
	}
}

func TestListEndpointsArePaged(t *testing.T) {
	srv, _, _ := regtestServer(t)
	// Five pending payments.
	for i := 0; i < 5; i++ {
		to, _ := wallet.New()
		if m, code := postObj(t, srv.URL+"/send", map[string]any{"to": to.Address(), "amount": core.Coin}); code != http.StatusOK {
			t.Fatalf("send: %d %v", code, m)
		}
	}
	get := func(path string) ([]core.Transaction, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var txs []core.Transaction
		if err := json.NewDecoder(resp.Body).Decode(&txs); err != nil {
			t.Fatal(err)
		}
		return txs, resp.Header.Get("X-Total-Count")
	}
	all, total := get("/mempool")
	if len(all) != 5 || total != "5" {
		t.Fatalf("/mempool = %d entries (total %s), want 5", len(all), total)
	}
	page, _ := get("/mempool?from=1&limit=2")
	if len(page) != 2 || page[0].Hash() != all[1].Hash() || page[1].Hash() != all[2].Hash() {
		t.Fatal("from=1&limit=2 is not entries 1..2 of the stable order")
	}
	last, _ := get("/mempool?last=2")
	if len(last) != 2 || last[1].Hash() != all[4].Hash() {
		t.Fatal("last=2 is not the final two entries")
	}
	if past, _ := get("/mempool?from=99"); len(past) != 0 {
		t.Fatal("a page past the end must be empty")
	}
	for _, p := range []string{"/names?limit=1", "/assets?last=3", "/names?from=0"} {
		if code := request(t, "GET", srv.URL+p, "", nil); code != http.StatusOK {
			t.Errorf("GET %s = %d", p, code)
		}
	}
	if code := request(t, "GET", srv.URL+"/mempool?limit=0", "", nil); code != http.StatusBadRequest {
		t.Errorf("limit=0 = %d, want 400", code)
	}
}

func postWithKey(t *testing.T, url, key string, body any) (map[string]any, int, http.Header) {
	t.Helper()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return m, resp.StatusCode, resp.Header
}

// A retried /send with the same Idempotency-Key must not pay twice.
func TestSendIdempotencyKey(t *testing.T) {
	srv, _, _ := regtestServer(t)
	bob, _ := wallet.New()
	body := map[string]any{"to": bob.Address(), "amount": core.Coin}
	first, code, _ := postWithKey(t, srv.URL+"/send", "pay-42", body)
	if code != http.StatusOK {
		t.Fatalf("first send: %d %v", code, first)
	}
	again, code, hdr := postWithKey(t, srv.URL+"/send", "pay-42", body)
	if code != http.StatusOK || again["hash"] != first["hash"] || hdr.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("retry = %d %v (replayed=%q), want the first answer replayed", code, again, hdr.Get("Idempotent-Replayed"))
	}
	var pool []core.Transaction
	resp, _ := http.Get(srv.URL + "/mempool")
	_ = json.NewDecoder(resp.Body).Decode(&pool)
	resp.Body.Close()
	if len(pool) != 1 {
		t.Fatalf("mempool holds %d transactions after a retried send, want 1", len(pool))
	}
	body["amount"] = 2 * core.Coin
	if _, code, _ := postWithKey(t, srv.URL+"/send", "pay-42", body); code != http.StatusUnprocessableEntity {
		t.Fatalf("same key, different body = %d, want 422", code)
	}
	// A different key is a different payment.
	if _, code, _ := postWithKey(t, srv.URL+"/send", "pay-43", body); code != http.StatusOK {
		t.Fatalf("a new key = %d, want 200", code)
	}
}

// POST /invoice, pay it, mine a block: the invoice reads paid and a `paid` event
// is on the stream.
func TestInvoicePaidEvent(t *testing.T) {
	srv, _, _ := regtestServer(t)
	shop, _ := wallet.New()
	inv, code := postObj(t, srv.URL+"/invoice", map[string]any{"amount": 3 * core.Coin, "address": shop.Address(), "memo": "tea"})
	if code != http.StatusOK || inv["status"] != "pending" || !strings.HasPrefix(inv["uri"].(string), "dnas:") {
		t.Fatalf("create invoice = %d %v", code, inv)
	}
	id := inv["id"].(string)
	// Underpaying does not settle it.
	if _, code := postObj(t, srv.URL+"/send", map[string]any{"to": shop.Address(), "amount": core.Coin, "fee": 1_000_000}); code != http.StatusOK {
		t.Fatal("send")
	}
	postObj(t, srv.URL+"/generate", map[string]any{"n": 1})
	if got := getObj(t, srv.URL+"/invoice/"+id)["status"]; got != "pending" {
		t.Fatalf("after an underpayment status = %v, want pending", got)
	}
	if _, code := postObj(t, srv.URL+"/send", map[string]any{"to": shop.Address(), "amount": 3 * core.Coin, "fee": 1_000_000}); code != http.StatusOK {
		t.Fatal("send")
	}
	postObj(t, srv.URL+"/generate", map[string]any{"n": 1})
	got := getObj(t, srv.URL+"/invoice/"+id)
	if got["status"] != "paid" || got["paid_tx"] == "" || got["confirmations"].(float64) < 1 {
		t.Fatalf("after paying status = %v", got)
	}
	evs := readEvents(t, srv.URL+"/events?since=0&type=paid", nil, 1, 3*time.Second)
	if len(evs) != 1 || !strings.Contains(evs[0].data, id) {
		t.Fatalf("paid events = %+v", evs)
	}
	if code := request(t, "GET", srv.URL+"/invoice/nope", "", nil); code != http.StatusNotFound {
		t.Fatalf("unknown invoice = %d, want 404", code)
	}
	if _, code := postObj(t, srv.URL+"/invoice", map[string]any{"amount": 0}); code != http.StatusBadRequest {
		t.Fatalf("a zero invoice = %d, want 400", code)
	}
}

func rpc(t *testing.T, url, body string, hdr map[string]string) (any, int) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url+"/rpc", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var v any
	_ = json.NewDecoder(resp.Body).Decode(&v)
	return v, resp.StatusCode
}

func TestJSONRPC(t *testing.T) {
	srv, chain, w := testServer(t)
	v, _ := rpc(t, srv.URL, `{"jsonrpc":"2.0","method":"get_info","id":1}`, nil)
	res := v.(map[string]any)
	if res["id"].(float64) != 1 || res["result"].(map[string]any)["height"].(float64) != float64(chain.Height()) {
		t.Fatalf("get_info = %v", res)
	}
	// A path parameter by name.
	v, _ = rpc(t, srv.URL, fmt.Sprintf(`{"jsonrpc":"2.0","method":"get_balance_address","params":{"address":%q},"id":"b"}`, w.Address()), nil)
	if bal := v.(map[string]any)["result"].(map[string]any)["address"]; bal != w.Address() {
		t.Fatalf("get_balance_address = %v", v)
	}
	// Unknown method, bad version, and a batch with a notification in it.
	v, _ = rpc(t, srv.URL, `{"jsonrpc":"2.0","method":"nope","id":2}`, nil)
	if v.(map[string]any)["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("unknown method = %v", v)
	}
	v, _ = rpc(t, srv.URL, `[{"jsonrpc":"2.0","method":"get_info","id":1},{"jsonrpc":"2.0","method":"get_supply"},{"jsonrpc":"2.0","method":"rpc.discover","id":3}]`, nil)
	batch := v.([]any)
	if len(batch) != 2 {
		t.Fatalf("batch answered %d calls, want 2 (one was a notification)", len(batch))
	}
	methods := batch[1].(map[string]any)["result"].([]any)
	found := false
	for _, m := range methods {
		if m.(map[string]any)["method"] == "post_send" {
			found = m.(map[string]any)["auth"].(bool)
		}
	}
	if !found {
		t.Fatal("rpc.discover does not list post_send as needing auth")
	}
	if _, code := rpc(t, srv.URL, `not json`, nil); code != http.StatusOK {
		t.Fatalf("a parse error is still a 200 JSON-RPC answer, got %d", code)
	}
}

// A method inherits its route's auth: post_send through /rpc needs the token
// exactly as POST /send does.
func TestJSONRPCHonoursAuth(t *testing.T) {
	w, _ := wallet.New()
	n := node.New(node.Config{ListenAddr: ":0"}, core.NewBlockchain(), core.NewMempool(), w)
	srv := httptest.NewServer(api.NewWithToken(n, "tok").Handler())
	t.Cleanup(srv.Close)
	bob, _ := wallet.New()
	call := fmt.Sprintf(`{"jsonrpc":"2.0","method":"post_send","params":{"to":%q,"amount":1},"id":1}`, bob.Address())
	v, _ := rpc(t, srv.URL, call, nil)
	e := v.(map[string]any)["error"].(map[string]any)
	if e["data"].(map[string]any)["status"].(float64) != http.StatusUnauthorized {
		t.Fatalf("post_send without a token = %v, want a 401 error", e)
	}
	v, _ = rpc(t, srv.URL, call, map[string]string{"Authorization": "Bearer tok"})
	if e, ok := v.(map[string]any)["error"].(map[string]any); ok && e["data"].(map[string]any)["status"].(float64) == http.StatusUnauthorized {
		t.Fatalf("post_send with the token was still refused: %v", e)
	}
}
