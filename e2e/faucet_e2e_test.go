//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The faucet exists only on regtest, which is also the only network every node
// in this suite runs — so these are the tests that would silently pass on a
// misconfigured network and have to assert what /info reports as well.

func TestFaucetHandsOutCoinOverHTTP(t *testing.T) {
	n := startNode(t, nodeOpts{name: "faucet", extra: []string{"-faucet"}})
	fundNode(t, n) // the faucet spends the node's own wallet, so it must hold coin

	var info map[string]any
	n.getJSON("/info", &info)
	if info["faucet"] != true {
		t.Fatalf("/info says faucet=%v, want true on a regtest node started with -faucet", info["faucet"])
	}

	bob := newWallet(t, n.dir, "faucet-bob.json")
	code, body := n.post("/faucet", map[string]string{"address": bob})
	if code != 200 {
		t.Fatalf("faucet: status %d, body %v", code, body)
	}
	n.generate(1)
	if bal := n.balance(bob); bal == 0 {
		t.Fatal("the faucet payment never reached the recipient")
	}

	// The cooldown is per requester as well as per address, so a second ask from
	// the same client is refused even for a different address.
	carol := newWallet(t, n.dir, "faucet-carol.json")
	if code, _ := n.post("/faucet", map[string]string{"address": carol}); code != 400 {
		t.Fatalf("second faucet request status = %d, want 400 (cooldown)", code)
	}
}

func TestFaucetRefusedWithoutTheFlag(t *testing.T) {
	n := startNode(t, nodeOpts{name: "nofaucet"})
	bob := newWallet(t, n.dir, "nofaucet-bob.json")
	if code, _ := n.post("/faucet", map[string]string{"address": bob}); code != 403 {
		t.Fatalf("faucet status = %d, want 403 on a node that was not started with -faucet", code)
	}
}

func TestFaucetCLIFundsAWallet(t *testing.T) {
	n := startNode(t, nodeOpts{name: "faucetcli", extra: []string{"-faucet"}})
	fundNode(t, n)
	bob := newWallet(t, n.dir, "cli-bob.json")

	out := n.cli("faucet", "-api", n.apiAddr, "-address", bob)
	mustContain(t, out, "faucet sent", "faucet cli")
	n.generate(1)
	if bal := n.balance(bob); bal == 0 {
		t.Fatal("the CLI faucet did not fund the wallet")
	}
}

// The hosted faucet: a public listener with proof of work, which serves only
// the faucet, pays without the API token, and which the CLI can claim from by
// solving the challenge itself.
func TestFaucetPublicListenerWithProofOfWork(t *testing.T) {
	faucetAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	n := startNode(t, nodeOpts{name: "faucetpub", extra: []string{
		"-faucet", "-faucetpow", "14", "-faucetlisten", faucetAddr,
	}})
	fundNode(t, n)
	base := "http://" + faucetAddr

	var info map[string]any
	waitFor(t, 10*time.Second, "faucet listener up", func() bool {
		resp, err := httpGet(base + "/info")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(&info) == nil
	})
	if info["pow_bits"] != float64(14) || info["enabled"] != true {
		t.Fatalf("faucet /info = %v, want enabled with 14 bits", info)
	}

	// Without a solution: refused, and told why.
	bob := newWallet(t, n.dir, "pub-bob.json")
	data, _ := json.Marshal(map[string]string{"address": bob})
	resp, err := http.Post(base+"/faucet", "application/json", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(raw), "proof of work") {
		t.Fatalf("unsolved claim = %d %s, want 400 naming the proof of work", resp.StatusCode, raw)
	}

	// Nothing else is served there — in particular nothing that spends.
	for _, path := range []string{"/send", "/wallet", "/peers", "/openapi.json"} {
		resp, err := httpGet(base + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("GET %s on the faucet listener = %d, want 404", path, resp.StatusCode)
		}
	}

	// The CLI fetches a challenge, grinds it, and claims.
	out := runCLI(t, n.dir, "faucet", "-api", faucetAddr, "-address", bob)
	mustContain(t, out, "solving the faucet's proof of work (14 bits)", "faucet cli pow")
	mustContain(t, out, "faucet sent", "faucet cli pow")
	n.generate(1)
	if bal := n.balance(bob); bal == 0 {
		t.Fatal("the proof-of-work claim never reached the recipient")
	}
}
