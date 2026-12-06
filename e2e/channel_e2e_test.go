//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// Payment channels end to end through `dnas channel`, both ways one can end:
// the receiver closing with the latest settlement, and the funder taking the
// capacity back once the refund unlocks. The order of the protocol is the thing
// under test as much as the coin — funding before the refund is armed, a stale
// settlement, and an early refund must all be refused.
func TestChannelCloseEndToEnd(t *testing.T) {
	extra := append([]string{"-upgrades", "multioutput:0"}, noAPILimit...)
	n := startNode(t, nodeOpts{name: "channel", extra: extra})
	fundNode(t, n)

	funder := newWallet(t, n.dir, "funder.json")
	receiver := newWallet(t, n.dir, "receiver.json")
	receiverPub := pubkeyOf(t, n.dir, "receiver.json")
	n.send(funder, 10*Coin, testFee)
	n.generate(1)

	api := []string{"-api", n.apiAddr}
	ch := func(args ...string) string { return n.cli(append([]string{"channel"}, args...)...) }
	chFail := func(args ...string) cliResult { return n.cliAllowFail(append([]string{"channel"}, args...)...) }

	open := ch(append([]string{"open", "-key", "funder.json", "-peer-pubkey", receiverPub,
		"-amount", "5", "-fee", "0.001", "-expire-in", "50",
		"-o", "funder-channel.json", "-refund-out", "refund-request.json"}, api...)...)
	mustContain(t, open, "wrote funder-channel.json", "channel open")

	// Funding before the receiver has countersigned the refund would leave the
	// capacity spendable only with the receiver's cooperation: refused.
	if res := chFail(append([]string{"fund", "-in", "funder-channel.json", "-key", "funder.json"}, api...)...); res.err == nil {
		t.Fatalf("channel fund succeeded before the refund was armed:\n%s", res.out)
	}

	ch("countersign", "-in", "refund-request.json", "-key", "receiver.json",
		"-o", "signed-refund.json", "-channel-out", "receiver-channel.json")
	mustContain(t, ch("arm", "-in", "funder-channel.json", "-refund", "signed-refund.json"),
		"armed", "channel arm")
	mustContain(t, ch(append([]string{"fund", "-in", "funder-channel.json", "-key", "funder.json"}, api...)...),
		"funded", "channel fund")
	n.generate(1)

	// Two off-chain payments, each a new running total. Nothing touches the chain.
	height := n.height()
	ch("pay", "-in", "funder-channel.json", "-key", "funder.json", "-amount", "1", "-o", "s1.json")
	mustContain(t, ch("accept", "-in", "receiver-channel.json", "-settlement", "s1.json"),
		"running total 1.00000000", "accept first settlement")
	ch("pay", "-in", "funder-channel.json", "-key", "funder.json", "-add", "0.5", "-o", "s2.json")
	mustContain(t, ch("accept", "-in", "receiver-channel.json", "-settlement", "s2.json"),
		"running total 1.50000000", "accept second settlement")
	if n.height() != height || n.balance(receiver) != 0 {
		t.Fatal("an off-chain payment touched the chain")
	}

	// An older settlement pays the receiver less; accepting it would let the
	// funder roll a payment back.
	if res := chFail("accept", "-in", "receiver-channel.json", "-settlement", "s1.json"); res.err == nil {
		t.Fatalf("the receiver accepted a stale settlement:\n%s", res.out)
	}

	status := ch(append([]string{"status", "-in", "receiver-channel.json"}, api...)...)
	mustContain(t, status, "paid      1.50000000", "channel status")

	funderBefore := n.balance(funder)
	mustContain(t, ch(append([]string{"close", "-in", "receiver-channel.json", "-key", "receiver.json"}, api...)...),
		"closed", "channel close")
	n.generate(1)

	if bal := n.balance(receiver); bal != 150_000_000 {
		t.Fatalf("receiver holds %d after closing, want %d", bal, 150_000_000)
	}
	// Capacity 5, minus the 0.001 reserved fee, minus the 1.5 paid.
	wantBack := uint64(5*Coin - 100_000 - 150_000_000)
	if got := n.balance(funder) - funderBefore; got != wantBack {
		t.Fatalf("funder got %d back on close, want %d", got, wantBack)
	}

	// Closing twice is refused by the tool rather than rebroadcast.
	if res := chFail(append([]string{"close", "-in", "receiver-channel.json", "-key", "receiver.json"}, api...)...); res.err == nil {
		t.Fatalf("a closed channel closed again:\n%s", res.out)
	}
}

// TestChannelRefundAfterExpiry: the receiver never closes, so the funder takes
// the capacity back — but not one block before the refund unlocks.
func TestChannelRefundAfterExpiry(t *testing.T) {
	extra := append([]string{"-upgrades", "multioutput:0"}, noAPILimit...)
	n := startNode(t, nodeOpts{name: "channel-refund", extra: extra})
	fundNode(t, n)

	funder := newWallet(t, n.dir, "funder.json")
	newWallet(t, n.dir, "receiver.json")
	receiverPub := pubkeyOf(t, n.dir, "receiver.json")
	n.send(funder, 10*Coin, testFee)
	n.generate(1)

	api := []string{"-api", n.apiAddr}
	ch := func(args ...string) string { return n.cli(append([]string{"channel"}, args...)...) }

	open := ch(append([]string{"open", "-key", "funder.json", "-peer-pubkey", receiverPub,
		"-amount", "4", "-fee", "0.001", "-expire-in", "5",
		"-o", "funder-channel.json", "-refund-out", "refund-request.json"}, api...)...)
	expiry := n.height() + 5
	mustContain(t, open, "refund valid from height "+itoa(expiry), "channel open")
	ch("countersign", "-in", "refund-request.json", "-key", "receiver.json",
		"-o", "signed-refund.json", "-channel-out", "receiver-channel.json")
	ch("arm", "-in", "funder-channel.json", "-refund", "signed-refund.json")
	ch(append([]string{"fund", "-in", "funder-channel.json", "-key", "funder.json"}, api...)...)
	n.generate(1)
	afterFunding := n.balance(funder)

	// Before the expiry the tool refuses outright, saying how long is left.
	early := n.cliAllowFail(append([]string{"channel", "refund", "-in", "funder-channel.json", "-key", "funder.json"}, api...)...)
	if early.err == nil {
		t.Fatalf("a refund went through before the expiry:\n%s", early.out)
	}
	mustContain(t, early.out, "not valid yet", "early refund")

	for n.height() < expiry {
		n.generate(1)
	}
	refund := ch(append([]string{"refund", "-in", "funder-channel.json", "-key", "funder.json"}, api...)...)
	mustContain(t, refund, "refunded", "channel refund")
	n.generate(1)

	want := uint64(4*Coin - 100_000)
	if got := n.balance(funder) - afterFunding; got != want {
		t.Fatalf("refund returned %d to the funder, want %d", got, want)
	}
	if out := ch(append([]string{"status", "-in", "funder-channel.json"}, api...)...); !strings.Contains(out, "refund") {
		t.Fatalf("channel status printed nothing about the refund:\n%s", out)
	}
}
