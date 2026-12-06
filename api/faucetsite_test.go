package api_test

import (
	"bytes"
	"encoding/json"
	"errors"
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

// faucetSite serves the public faucet listener for a funded regtest node with
// the faucet on, and the node's MAIN API with a token, so the tests can check
// the two do not leak into each other.
func faucetSite(t *testing.T, cfg node.Config) (site, main *httptest.Server, n *node.Node) {
	t.Helper()
	onRegtest(t)
	w, err := wallet.New()
	if err != nil {
		t.Fatal(err)
	}
	chain := core.NewBlockchain()
	mineOnto(t, chain, w.Address(), nil)
	mature(t, chain)
	cfg.ListenAddr = ":0"
	cfg.Faucet = true
	n = node.New(cfg, chain, core.NewMempool(), w)
	t.Cleanup(n.Shutdown)
	fs, err := api.NewFaucetSite(n)
	if err != nil {
		t.Fatal(err)
	}
	site = httptest.NewServer(fs.Handler())
	t.Cleanup(site.Close)
	main = httptest.NewServer(api.NewWithToken(n, "s3cret").Handler())
	t.Cleanup(main.Close)
	return site, main, n
}

// claim solves the faucet's proof of work for addr and posts the claim.
func claim(t *testing.T, base, addr string) (map[string]any, int) {
	t.Helper()
	var ch node.FaucetChallenge
	resp, err := http.Get(base + "/faucet/challenge")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("challenge: status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(&ch); err != nil {
		t.Fatal(err)
	}
	return postObj(t, base+"/faucet", map[string]string{
		"address": addr, "challenge": ch.Challenge, "nonce": node.SolveFaucetPoW(ch.Challenge, addr, ch.Bits),
	})
}

// The public listener pays without a token even though the main API has one,
// and asks for proof of work when configured to.
func TestFaucetSitePaysWithoutToken(t *testing.T) {
	site, main, _ := faucetSite(t, node.Config{FaucetPoW: 8})
	r, _ := wallet.New()

	// The main API's POST /faucet is token-guarded.
	if _, code := postObj(t, main.URL+"/faucet", map[string]string{"address": r.Address()}); code != http.StatusUnauthorized {
		t.Fatalf("main API faucet without token = %d, want 401", code)
	}
	// Without a solution the public faucet refuses, naming the proof of work.
	res, code := postObj(t, site.URL+"/faucet", map[string]string{"address": r.Address()})
	if code != http.StatusBadRequest || !strings.Contains(res["error"].(string), "proof of work") {
		t.Fatalf("unsolved claim = %d %v, want 400 naming the proof of work", code, res)
	}
	res, code = claim(t, site.URL, r.Address())
	if code != http.StatusOK || res["to"] != r.Address() {
		t.Fatalf("solved claim = %d %v, want a payout", code, res)
	}
	// A second claim from the same /24 is refused on cooldown, with Retry-After.
	other, _ := wallet.New()
	var ch node.FaucetChallenge
	getInto(t, site.URL+"/faucet/challenge", &ch)
	body, _ := json.Marshal(map[string]string{"address": other.Address(), "challenge": ch.Challenge,
		"nonce": node.SolveFaucetPoW(ch.Challenge, other.Address(), ch.Bits)})
	resp, err := http.Post(site.URL+"/faucet", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("cooldown refusal = %d (Retry-After %q), want 400 with Retry-After",
			resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

// Nothing but the faucet is reachable through the public listener.
func TestFaucetSiteServesOnlyFaucetRoutes(t *testing.T) {
	site, _, _ := faucetSite(t, node.Config{})
	for _, path := range []string{"/send", "/wallet", "/balance/x", "/mine", "/peers", "/chain",
		"/openapi.json", "/metrics", "/generate", "/explorer", "/faucet/x", "/info/x"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			req, _ := http.NewRequest(method, site.URL+path, strings.NewReader("{}"))
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s = %d, want 404 on the faucet listener", method, path, resp.StatusCode)
			}
		}
	}
	// The four it does serve.
	resp, err := http.Get(site.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(page), "DNAS faucet") ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "connect-src 'self'") {
		t.Fatalf("GET / = %d, CSP %q", resp.StatusCode, resp.Header.Get("Content-Security-Policy"))
	}
	var info api.FaucetInfoResponse
	getInto(t, site.URL+"/info", &info)
	if !info.Enabled || info.Network != core.RegTest || info.AmountFmt == "" || info.BudgetLeftFmt != "unlimited" {
		t.Fatalf("/info = %+v", info)
	}
	var ch node.FaucetChallenge
	getInto(t, site.URL+"/faucet/challenge", &ch)
	if ch.Challenge == "" || ch.Expires <= time.Now().Unix() {
		t.Fatalf("challenge = %+v", ch)
	}
}

// The public listener keeps the main API's write rules.
func TestFaucetSiteWriteRules(t *testing.T) {
	site, _, _ := faucetSite(t, node.Config{})
	r, _ := wallet.New()
	body := `{"address":"` + r.Address() + `"}`

	resp, err := http.Post(site.URL+"/faucet", "text/plain", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain claim = %d, want 415", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodPost, site.URL+"/faucet", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin claim = %d, want 403", resp.StatusCode)
	}

	big := `{"address":"` + strings.Repeat("a", 100<<10) + `"}`
	resp, err = http.Post(site.URL+"/faucet", "application/json", strings.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized claim = %d, want 413", resp.StatusCode)
	}
}

// No faucet, no listener: mainnet refuses it, and so does a node without -faucet.
func TestFaucetSiteRefusedWithoutAFaucet(t *testing.T) {
	onRegtest(t)
	w, _ := wallet.New()
	n := node.New(node.Config{ListenAddr: ":0"}, core.NewBlockchain(), core.NewMempool(), w)
	t.Cleanup(n.Shutdown)
	if _, err := api.NewFaucetSite(n); !errors.Is(err, api.ErrFaucetListenNotAllowed) {
		t.Fatalf("faucet site without -faucet: %v", err)
	}

	m := node.New(node.Config{ListenAddr: ":0", Faucet: true}, core.NewBlockchain(), core.NewMempool(), w)
	t.Cleanup(m.Shutdown)
	if err := core.SetNetwork(core.MainNet); err != nil {
		t.Fatal(err)
	}
	if _, err := api.NewFaucetSite(m); !errors.Is(err, api.ErrFaucetListenNotAllowed) {
		t.Fatalf("faucet site on mainnet: %v", err)
	}
}

// The main API's /info advertises the proof of work, and serves challenges too.
func TestMainAPIFaucetChallenge(t *testing.T) {
	_, main, _ := faucetSite(t, node.Config{FaucetPoW: 12})
	info := getObj(t, main.URL+"/info")
	if info["faucet_pow_bits"] != float64(12) {
		t.Fatalf("/info faucet_pow_bits = %v, want 12", info["faucet_pow_bits"])
	}
	var ch node.FaucetChallenge
	getInto(t, main.URL+"/faucet/challenge", &ch)
	if ch.Bits != 12 || ch.Challenge == "" {
		t.Fatalf("challenge = %+v", ch)
	}
}

func getInto(t *testing.T, url string, v any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d", url, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}
