//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Bidirectional channels through `dnas channel -bidirectional`. The order of
// the handshake is the thing under test as much as the coin: funding before
// each party holds their own signed close is refused, a settled payment can
// be force-closed and the delayed output claimed, and publishing a revoked
// close is punished.

func TestBiChannelCloseAndClaim(t *testing.T) {
	n, api, alice, bob, ch := biChannelReady(t, "bi-close")

	mustContain(t, ch(append([]string{"pay", "-in", "alice-bi.json", "-key", "alice.json",
		"-amount", "1", "-o", "upd1.json"}, api...)...), "proposed state 1", "pay")
	mustContain(t, ch("accept", "-in", "bob-bi.json", "-key", "bob.json",
		"-update", "upd1.json", "-o", "upd1-acc.json"), "accepted state 1", "accept")
	mustContain(t, ch("commit", "-in", "alice-bi.json", "-key", "alice.json",
		"-accept", "upd1-acc.json", "-o", "rev1.json"), "committed state 1", "commit")
	mustContain(t, ch("finish", "-in", "bob-bi.json", "-revoke", "rev1.json",
		"-o", "ack1.json"), "settled state 1", "finish")
	mustContain(t, ch("done", "-in", "alice-bi.json", "-ack", "ack1.json"),
		"settled state 1", "done")

	mustContain(t, ch(append([]string{"pay", "-in", "bob-bi.json", "-key", "bob.json",
		"-amount", "0.25", "-o", "upd2.json"}, api...)...), "proposed state 2", "pay back")
	ch("accept", "-in", "alice-bi.json", "-key", "alice.json", "-update", "upd2.json", "-o", "upd2-acc.json")
	ch("commit", "-in", "bob-bi.json", "-key", "bob.json", "-accept", "upd2-acc.json", "-o", "rev2.json")
	ch("finish", "-in", "alice-bi.json", "-revoke", "rev2.json", "-o", "ack2.json")
	ch("done", "-in", "bob-bi.json", "-ack", "ack2.json")

	aliceBefore := n.balance(alice)
	bobBefore := n.balance(bob)
	mustContain(t, ch(append([]string{"close", "-in", "alice-bi.json", "-key", "alice.json"}, api...)...),
		"force-closed state 2", "close")
	n.generate(1)

	// Alice closed: Bob is paid immediately (5 + 1 - 0.25 = 5.75).
	if got := n.balance(bob) - bobBefore; got != 575_000_000 {
		t.Fatalf("Bob received %d on Alice's close, want %d", got, 575_000_000)
	}

	early := ch(append([]string{"watch", "-in", "alice-bi.json", "-key", "alice.json", "-once"}, api...)...)
	if strings.Contains(early, "claimed delayed") {
		t.Fatalf("Alice claimed the delayed output before the timeout:\n%s", early)
	}
	claimed := false
	for i := 0; i < 30; i++ {
		n.generate(1)
		out := ch(append([]string{"watch", "-in", "alice-bi.json", "-key", "alice.json", "-once"}, api...)...)
		if strings.Contains(out, "claimed delayed") {
			n.generate(1)
			claimed = true
			break
		}
	}
	if !claimed {
		t.Fatal("Alice never claimed the delayed output")
	}
	// 5 - 1 + 0.25 = 4.25, minus the 0.001 HTLC sweep fee.
	if got := n.balance(alice) - aliceBefore; got != 424_900_000 {
		t.Fatalf("Alice claimed %d, want %d", got, 424_900_000)
	}
}

func TestBiChannelPunishesARevokedClose(t *testing.T) {
	n, api, _, bob, ch := biChannelReady(t, "bi-punish")

	stale, err := os.ReadFile(filepath.Join(n.dir, "alice-bi.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.dir, "alice-stale.json"), stale, 0o600); err != nil {
		t.Fatal(err)
	}

	ch(append([]string{"pay", "-in", "alice-bi.json", "-key", "alice.json",
		"-amount", "2", "-o", "upd.json"}, api...)...)
	ch("accept", "-in", "bob-bi.json", "-key", "bob.json", "-update", "upd.json", "-o", "upd-acc.json")
	ch("commit", "-in", "alice-bi.json", "-key", "alice.json", "-accept", "upd-acc.json", "-o", "rev.json")
	ch("finish", "-in", "bob-bi.json", "-revoke", "rev.json", "-o", "ack.json")
	ch("done", "-in", "alice-bi.json", "-ack", "ack.json")

	bobBefore := n.balance(bob)
	mustContain(t, ch(append([]string{"close", "-in", "alice-stale.json", "-key", "alice.json"}, api...)...),
		"force-closed state 0", "stale close")
	n.generate(1)

	// The revoked close pays Bob his opening 5 immediately, and Alice's 5
	// into the opening HTLC, which Bob can now take.
	if got := n.balance(bob) - bobBefore; got != 5*Coin {
		t.Fatalf("Bob received %d from the stale close, want %d", got, 5*Coin)
	}
	out := ch(append([]string{"watch", "-in", "bob-bi.json", "-key", "bob.json", "-once"}, api...)...)
	mustContain(t, out, "punished revoked state 0", "punish")
	n.generate(1)
	// 5 locked in the HTLC, minus the 0.001 sweep fee.
	if got := n.balance(bob) - bobBefore; got != 5*Coin+499_900_000 {
		t.Fatalf("Bob holds +%d after the penalty, want %d", got, 5*Coin+499_900_000)
	}
}

func TestBiChannelFundRefusedUntilArmed(t *testing.T) {
	extra := append([]string{"-upgrades", "multioutput:0"}, noAPILimit...)
	n := startNode(t, nodeOpts{name: "bi-arm", extra: extra})
	fundNode(t, n)
	alice := newWallet(t, n.dir, "alice.json")
	newWallet(t, n.dir, "bob.json")
	bobPub := pubkeyOf(t, n.dir, "bob.json")
	n.send(alice, 10*Coin, testFee)
	n.generate(1)

	api := []string{"-api", n.apiAddr}
	ch := func(args ...string) string { return n.cli(append([]string{"channel"}, args...)...) }
	ch(append([]string{"open", "-bidirectional", "-key", "alice.json", "-peer-pubkey", bobPub,
		"-amount", "5", "-peer-amount", "5", "-fee", "0.001", "-delay", "20",
		"-o", "alice-bi.json", "-offer-out", "bi-offer.json"}, api...)...)
	res := n.cliAllowFail(append([]string{"channel", "fund", "-in", "alice-bi.json", "-key", "alice.json"}, api...)...)
	if res.err == nil {
		t.Fatalf("fund succeeded before the close was armed:\n%s", res.out)
	}
	mustContain(t, res.out, "refusing to fund", "fund before arm")
}

// biChannelReady opens, arms and funds a bidirectional channel of 5+5.
func biChannelReady(t *testing.T, name string) (n *node, api []string, alice, bob string, ch func(...string) string) {
	t.Helper()
	extra := append([]string{"-upgrades", "multioutput:0"}, noAPILimit...)
	n = startNode(t, nodeOpts{name: name, extra: extra})
	fundNode(t, n)
	alice = newWallet(t, n.dir, "alice.json")
	bob = newWallet(t, n.dir, "bob.json")
	bobPub := pubkeyOf(t, n.dir, "bob.json")
	n.send(alice, 10*Coin, testFee)
	n.send(bob, 10*Coin, testFee)
	n.generate(1)

	api = []string{"-api", n.apiAddr}
	ch = func(args ...string) string { return n.cli(append([]string{"channel"}, args...)...) }

	ch(append([]string{"open", "-bidirectional", "-key", "alice.json", "-peer-pubkey", bobPub,
		"-amount", "5", "-peer-amount", "5", "-fee", "0.001", "-delay", "20",
		"-o", "alice-bi.json", "-offer-out", "bi-offer.json"}, api...)...)
	ch("countersign", "-bidirectional", "-in", "bi-offer.json", "-key", "bob.json",
		"-o", "bi-accept.json", "-channel-out", "bob-bi.json")
	mustContain(t, ch("arm", "-in", "alice-bi.json", "-key", "alice.json", "-accept", "bi-accept.json"),
		"armed", "alice arm")
	mustContain(t, ch("arm", "-in", "bob-bi.json", "-key", "bob.json", "-ack", "channel-arm-ack.json"),
		"armed", "bob arm")
	mustContain(t, ch(append([]string{"fund", "-in", "alice-bi.json", "-key", "alice.json"}, api...)...),
		"funded", "alice fund")
	mustContain(t, ch(append([]string{"fund", "-in", "bob-bi.json", "-key", "bob.json"}, api...)...),
		"funded", "bob fund")
	n.generate(1)
	return n, api, alice, bob, ch
}
