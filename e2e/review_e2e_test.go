//go:build e2e

package e2e

import (
	"net/http"
	"strings"
	"testing"
)

// A channel's settlements are claims on coin in the channel address, and that
// address is derived from the two keys alone — so both "is it funded?" and
// "has this pair used it before?" are facts about the chain that the tool must
// check rather than assume. Before it did:
//
//   - `channel accept` took a settlement from a channel nobody had funded, and
//   - a second channel between the same two keys could be funded although its
//     refund and every settlement (all signed for nonce 0 of an address already
//     past nonce 0) could never confirm — the capacity was simply locked.
func TestChannelChecksTheChainBeforeTrustingIt(t *testing.T) {
	extra := append([]string{"-upgrades", "multioutput:0"}, noAPILimit...)
	n := startNode(t, nodeOpts{name: "channel-proven", extra: extra})
	fundNode(t, n)

	funder := newWallet(t, n.dir, "funder.json")
	receiver := newWallet(t, n.dir, "receiver.json")
	receiverPub := pubkeyOf(t, n.dir, "receiver.json")
	n.send(funder, 20*Coin, testFee)
	n.generate(1)

	api := []string{"-api", n.apiAddr}
	ch := func(args ...string) string { return n.cli(append([]string{"channel"}, args...)...) }
	chFail := func(args ...string) cliResult { return n.cliAllowFail(append([]string{"channel"}, args...)...) }
	withAPI := func(args ...string) []string { return append(args, api...) }

	// open → countersign → arm, with the given file prefix.
	prepare := func(p string) {
		t.Helper()
		ch(withAPI("open", "-key", "funder.json", "-peer-pubkey", receiverPub,
			"-amount", "5", "-fee", "0.001", "-expire-in", "50",
			"-o", p+"funder.json", "-refund-out", p+"refund-request.json")...)
		ch("countersign", "-in", p+"refund-request.json", "-key", "receiver.json",
			"-o", p+"signed-refund.json", "-channel-out", p+"receiver.json")
		mustContain(t, ch("arm", "-in", p+"funder.json", "-refund", p+"signed-refund.json"), "armed", "channel arm")
	}

	prepare("a-")
	mustContain(t, ch(withAPI("fund", "-in", "a-funder.json", "-key", "funder.json")...), "funded", "channel fund")
	// The funding is broadcast but not mined: the funder can sign a settlement,
	// and on the chain there is nothing behind it yet.
	ch("pay", "-in", "a-funder.json", "-key", "funder.json", "-amount", "1", "-o", "a-s1.json")
	res := chFail(withAPI("accept", "-in", "a-receiver.json", "-settlement", "a-s1.json")...)
	if res.err == nil {
		t.Fatalf("a settlement from a channel with no confirmed funding was accepted with the node to ask:\n%s", res.out)
	}

	n.generate(1)
	mustContain(t, ch(withAPI("accept", "-in", "a-receiver.json", "-settlement", "a-s1.json")...),
		"running total 1.00000000", "accept once the channel is funded")
	mustContain(t, ch(withAPI("close", "-in", "a-receiver.json", "-key", "receiver.json")...), "closed", "channel close")
	n.generate(1)
	if bal := n.balance(receiver); bal != 1*Coin {
		t.Fatalf("receiver holds %d after closing, want %d", bal, 1*Coin)
	}

	// The same two keys again: the address is the same and is now past nonce 0.
	prepare("b-")
	before := n.balance(funder)
	res = chFail(withAPI("fund", "-in", "b-funder.json", "-key", "funder.json")...)
	if res.err == nil {
		t.Fatalf("a second channel on a spent channel address was funded:\n%s", res.out)
	}
	n.generate(1)
	if got := n.balance(funder); got != before {
		t.Fatalf("the refused funding still moved coin: funder went from %d to %d", before, got)
	}
}

// The explorer page and the read endpoints behind it, as the real binary serves
// them: the page carries the headers that bound what an injected script could
// do and no longer builds an inline handler from an address, and the two
// endpoints that took an unbounded caller-chosen amount of work answer a hostile
// request normally.
func TestExplorerAndReadEndpointsAreHardened(t *testing.T) {
	n := startNode(t, nodeOpts{name: "explorer-hardened", extra: noAPILimit})
	n.generate(3)

	resp, err := httpGet(n.url("/"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "connect-src 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("explorer Content-Security-Policy %q lacks %q", csp, want)
		}
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("explorer X-Content-Type-Options = %q", got)
	}
	_, page := n.get("/")
	if strings.Contains(page, `onclick="searchAddress(`) {
		t.Error("the explorer still builds an inline click handler from an address")
	}

	if code, body := n.get("/series?from=18446744073709551615"); code != http.StatusOK {
		t.Errorf("/series with from beyond int range = %d %s", code, body)
	}
	var stats struct {
		Window int `json:"window"`
	}
	n.getJSON("/chainstats?window=2000000000", &stats)
	if stats.Window != int(n.height())+1 {
		t.Errorf("/chainstats window = %d on a chain of %d blocks", stats.Window, n.height()+1)
	}
	// And the node is still there to say so.
	if code, _ := n.get("/info"); code != http.StatusOK {
		t.Fatalf("/info = %d after the hostile requests", code)
	}
}
