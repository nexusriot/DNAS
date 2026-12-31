//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelativeHTLCRefund(t *testing.T) {
	extra := append([]string{"-upgrades", "csv:0"}, noAPILimit...)
	n := startNode(t, nodeOpts{name: "csv-htlc", extra: extra})
	fundNode(t, n)

	alice := newWallet(t, n.dir, "alice.json")
	bob := newWallet(t, n.dir, "bob.json")
	alicePub := pubkeyOf(t, n.dir, "alice.json")
	bobPub := pubkeyOf(t, n.dir, "bob.json")
	_, hash := htlcSecret(t, n)

	out := n.cli("htlc", "address", "-hash", hash, "-recipient", alicePub, "-sender", bobPub, "-delay", "3")
	addr := scanAddress(out)
	if addr == "" {
		t.Fatalf("htlc address printed no address:\n%s", out)
	}
	n.send(addr, 8*Coin, testFee)
	n.generate(1)

	refund := n.cli("htlc", "refund", "-api", n.apiAddr, "-wallet", "bob.json",
		"-hash", hash, "-recipient", alicePub, "-delay", "3",
		"-to", bob, "-fee", itoa(testFee))
	mustContain(t, refund, "submitted refund", "relative refund")
	if n.balance(bob) != 0 {
		t.Fatal("relative refund was mined in the funding block")
	}

	claimed := false
	for i := 0; i < 8; i++ {
		n.generate(1)
		if n.balance(bob) > 0 {
			claimed = true
			break
		}
	}
	if !claimed {
		t.Fatal("relative refund never became minable")
	}
	_ = alice
}

func TestBiChannelRelativeCloseAndClaim(t *testing.T) {
	n, api, alice, _, ch := biChannelReadyRelative(t, "bi-rel")
	_ = alice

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

	aliceBefore := n.balance(alice)
	mustContain(t, ch(append([]string{"close", "-in", "alice-bi.json", "-key", "alice.json"}, api...)...),
		"force-closed state 1", "close")
	n.generate(1)

	early := ch(append([]string{"watch", "-in", "alice-bi.json", "-key", "alice.json", "-once"}, api...)...)
	if strings.Contains(early, "claimed delayed") {
		t.Fatalf("Alice claimed the delayed output before the relative delay:\n%s", early)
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
		t.Fatal("Alice never claimed the relative delayed output")
	}
	// 5 - 1 = 4, minus the 0.001 HTLC sweep fee.
	if got := n.balance(alice) - aliceBefore; got != 399_900_000 {
		t.Fatalf("Alice claimed %d, want %d", got, 399_900_000)
	}
}

func TestBiChannelCooperativeClose(t *testing.T) {
	n, api, alice, bob, ch := biChannelReady(t, "bi-settle")

	mustContain(t, ch(append([]string{"pay", "-in", "alice-bi.json", "-key", "alice.json",
		"-amount", "1", "-o", "upd1.json"}, api...)...), "proposed state 1", "pay")
	ch("accept", "-in", "bob-bi.json", "-key", "bob.json", "-update", "upd1.json", "-o", "upd1-acc.json")
	ch("commit", "-in", "alice-bi.json", "-key", "alice.json", "-accept", "upd1-acc.json", "-o", "rev1.json")
	ch("finish", "-in", "bob-bi.json", "-revoke", "rev1.json", "-o", "ack1.json")
	ch("done", "-in", "alice-bi.json", "-ack", "ack1.json")

	aliceBefore := n.balance(alice)
	bobBefore := n.balance(bob)
	mustContain(t, ch(append([]string{"settle", "-in", "alice-bi.json", "-key", "alice.json",
		"-o", "settle.json"}, api...)...), "proposed cooperative close", "settle propose")
	mustContain(t, ch(append([]string{"settle", "-in", "bob-bi.json", "-key", "bob.json",
		"-accept", "settle.json"}, api...)...), "cooperatively closed", "settle accept")
	n.generate(1)

	if got := n.balance(alice) - aliceBefore; got != 4*Coin {
		t.Fatalf("Alice received %d on cooperative close, want %d", got, 4*Coin)
	}
	if got := n.balance(bob) - bobBefore; got != 6*Coin {
		t.Fatalf("Bob received %d on cooperative close, want %d", got, 6*Coin)
	}
}

func TestBiChannelWatchtowerPunishes(t *testing.T) {
	n, api, _, bob, ch := biChannelReady(t, "bi-tower")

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

	mustContain(t, ch(append([]string{"tower-export", "-in", "bob-bi.json", "-key", "bob.json",
		"-o", "bob-tower.json"}, api...)...), "exported 1 justice claim", "tower export")

	bobBefore := n.balance(bob)
	mustContain(t, ch(append([]string{"close", "-in", "alice-stale.json", "-key", "alice.json"}, api...)...),
		"force-closed state 0", "stale close")
	n.generate(1)

	out := ch(append([]string{"tower-watch", "-in", "bob-tower.json", "-once"}, api...)...)
	mustContain(t, out, "justice claim", "tower watch")
	n.generate(1)
	if got := n.balance(bob) - bobBefore; got != 5*Coin+499_900_000 {
		t.Fatalf("Bob holds +%d after the watchtower penalty, want %d", got, 5*Coin+499_900_000)
	}
}

func biChannelReadyRelative(t *testing.T, name string) (n *node, api []string, alice, bob string, ch func(...string) string) {
	t.Helper()
	extra := append([]string{"-upgrades", "multioutput:0,csv:0"}, noAPILimit...)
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

	ch(append([]string{"open", "-bidirectional", "-relative", "-key", "alice.json", "-peer-pubkey", bobPub,
		"-amount", "5", "-peer-amount", "5", "-fee", "0.001", "-delay", "8",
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
