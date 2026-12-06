package node

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// powBits keeps the tests fast: enough work that a wrong nonce fails, little
// enough that solving takes microseconds.
const powBits = 8

func TestFaucetPoWValidSolutionRedeemsOnce(t *testing.T) {
	p := newFaucetPoW()
	now := time.Now()
	ch, _ := p.issue(powBits, now)
	addr := "dnasaddress"
	nonce := SolveFaucetPoW(ch, addr, powBits)
	if err := p.redeem(ch, addr, nonce, powBits, now); err != nil {
		t.Fatalf("a valid solution was refused: %v", err)
	}
	err := p.redeem(ch, addr, nonce, powBits, now)
	if err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("a spent challenge was accepted again: %v", err)
	}
	// Handed back (the claim failed for another reason): usable once more.
	p.unspend(ch)
	if err := p.redeem(ch, addr, nonce, powBits, now); err != nil {
		t.Fatalf("an unspent challenge was refused: %v", err)
	}
}

func TestFaucetPoWRejectsInsufficientWork(t *testing.T) {
	p := newFaucetPoW()
	now := time.Now()
	ch, _ := p.issue(powBits, now)
	// Find a nonce that does NOT meet the target.
	var bad string
	for i := 0; ; i++ {
		bad = string(rune('a' + i%26))
		bad = strings.Repeat(bad, 1+i/26)
		if leadingZeroBits(powDigest(ch, "addr", bad)) < powBits {
			break
		}
	}
	if err := p.redeem(ch, "addr", bad, powBits, now); !errors.Is(err, ErrFaucetPoW) {
		t.Fatalf("insufficient work accepted: %v", err)
	}
	if err := p.redeem(ch, "addr", "", powBits, now); !errors.Is(err, ErrFaucetPoW) {
		t.Fatalf("a missing nonce was accepted: %v", err)
	}
}

// The address is inside the hash: a solution intercepted on its way to the
// faucet cannot be redirected to another recipient.
func TestFaucetPoWBoundToAddress(t *testing.T) {
	p := newFaucetPoW()
	now := time.Now()
	// At 8 bits a nonce for one address meets the target for another 1/256 of
	// the time, so take a challenge where it does not.
	for range 64 {
		ch, _ := p.issue(powBits, now)
		nonce := SolveFaucetPoW(ch, "alice", powBits)
		if leadingZeroBits(powDigest(ch, "mallory", nonce)) >= powBits {
			continue
		}
		if err := p.redeem(ch, "mallory", nonce, powBits, now); !errors.Is(err, ErrFaucetPoW) {
			t.Fatalf("a solution for alice paid mallory: %v", err)
		}
		if err := p.redeem(ch, "alice", nonce, powBits, now); err != nil {
			t.Fatalf("the refused redirect should not have spent alice's challenge: %v", err)
		}
		return
	}
	t.Fatal("could not find a challenge to test with")
}

func TestFaucetPoWRejectsExpiredAndForgedChallenges(t *testing.T) {
	p := newFaucetPoW()
	now := time.Now()
	ch, exp := p.issue(powBits, now)
	nonce := SolveFaucetPoW(ch, "addr", powBits)
	if err := p.redeem(ch, "addr", nonce, powBits, exp.Add(time.Second)); err == nil ||
		!strings.Contains(err.Error(), "expired") {
		t.Fatalf("an expired challenge was accepted: %v", err)
	}

	// A challenge from another process (another secret) is not ours.
	other := newFaucetPoW()
	foreign, _ := other.issue(powBits, now)
	fn := SolveFaucetPoW(foreign, "addr", powBits)
	if err := p.redeem(foreign, "addr", fn, powBits, now); err == nil ||
		!strings.Contains(err.Error(), "not issued by this node") {
		t.Fatalf("a foreign challenge was accepted: %v", err)
	}

	// Tampering with the expiry breaks the MAC.
	tampered := "ff" + ch[2:]
	tn := SolveFaucetPoW(tampered, "addr", powBits)
	if err := p.redeem(tampered, "addr", tn, powBits, now); !errors.Is(err, ErrFaucetPoW) {
		t.Fatalf("a tampered challenge was accepted: %v", err)
	}
	if err := p.redeem("zz", "addr", "0", powBits, now); !errors.Is(err, ErrFaucetPoW) {
		t.Fatalf("a malformed challenge was accepted: %v", err)
	}
}

func TestFaucetRequesterKeyGroupsByPrefix(t *testing.T) {
	cases := []struct{ a, b string }{
		{"203.0.113.7", "203.0.113.250"},
		{"2001:db8:1:2::1", "2001:db8:1:ffff::9"},
	}
	for _, c := range cases {
		if FaucetRequesterKey(c.a) != FaucetRequesterKey(c.b) {
			t.Errorf("%s and %s should share a requester key", c.a, c.b)
		}
	}
	apart := []struct{ a, b string }{
		{"203.0.113.7", "203.0.114.7"},
		{"2001:db8:1::1", "2001:db8:2::1"},
	}
	for _, c := range apart {
		if FaucetRequesterKey(c.a) == FaucetRequesterKey(c.b) {
			t.Errorf("%s and %s should not share a requester key", c.a, c.b)
		}
	}
	if got := FaucetRequesterKey("label"); got != "label" {
		t.Errorf("a non-IP requester should be kept as is, got %q", got)
	}
}

func TestFaucetBudgetBucket(t *testing.T) {
	f := newFaucet()
	now := time.Now()
	const amount, budget = 10, 25 // two payouts' worth, and a half
	if err := f.claim([]string{"a"}, time.Second, amount, budget, now); err != nil {
		t.Fatal(err)
	}
	if err := f.claim([]string{"b"}, time.Second, amount, budget, now); err != nil {
		t.Fatal(err)
	}
	err := f.claim([]string{"c"}, time.Second, amount, budget, now)
	var wait *FaucetWaitError
	if !errors.As(err, &wait) || !errors.Is(err, ErrFaucetBudget) {
		t.Fatalf("a third payout fit in a budget for two: %v", err)
	}
	// 5 units short at 25/hour: 12 minutes.
	if wait.Wait < 11*time.Minute || wait.Wait > 13*time.Minute {
		t.Fatalf("budget wait = %s, want ~12m", wait.Wait)
	}
	// The refused claim stamped nothing: "c" is not on cooldown afterwards.
	if _, ok := f.last["c"]; ok {
		t.Fatal("a claim refused on budget stamped its requester's cooldown")
	}
	// The bucket refills over the hour.
	if err := f.claim([]string{"c"}, time.Second, amount, budget, now.Add(13*time.Minute)); err != nil {
		t.Fatalf("the budget did not refill: %v", err)
	}
	// Unlimited is unlimited.
	g := newFaucet()
	for i := range 100 {
		if err := g.claim([]string{string(rune('a' + i))}, time.Second, amount, FaucetUnlimited, now); err != nil {
			t.Fatalf("payout %d refused with no budget: %v", i, err)
		}
	}
}

// End to end through the node: with proof of work on, a claim without a
// solution is refused, a solved one pays, and the same solution cannot pay twice.
func TestFaucetRequestRequiresPoW(t *testing.T) {
	n, _ := faucetNode(t, Config{FaucetPoW: powBits, FaucetCooldown: time.Millisecond})
	if n.FaucetPoWBits() != powBits {
		t.Fatalf("FaucetPoWBits = %d, want %d", n.FaucetPoWBits(), powBits)
	}
	r, _ := wallet.New()
	if _, err := n.Faucet(r.Address()); !errors.Is(err, ErrFaucetPoW) {
		t.Fatalf("a claim without proof of work was not refused for it: %v", err)
	}
	ch := n.NewFaucetChallenge()
	nonce := SolveFaucetPoW(ch.Challenge, r.Address(), ch.Bits)
	claim := FaucetClaim{Address: r.Address(), Requester: "198.51.100.1", Challenge: ch.Challenge, Nonce: nonce}
	if _, err := n.FaucetRequest(claim); err != nil {
		t.Fatalf("a solved claim was refused: %v", err)
	}
	time.Sleep(5 * time.Millisecond) // past the cooldown
	claim.Requester = "192.0.2.1"
	if _, err := n.FaucetRequest(claim); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("one solution paid twice: %v", err)
	}
}

// A claim refused on cooldown hands its challenge back: the work was valid.
func TestFaucetCooldownRefusalReturnsTheChallenge(t *testing.T) {
	n, _ := faucetNode(t, Config{FaucetPoW: powBits, FaucetCooldown: time.Hour})
	r, _ := wallet.New()
	pay := func(requester string) error {
		ch := n.NewFaucetChallenge()
		_, err := n.FaucetRequest(FaucetClaim{Address: r.Address(), Requester: requester,
			Challenge: ch.Challenge, Nonce: SolveFaucetPoW(ch.Challenge, r.Address(), ch.Bits)})
		return err
	}
	if err := pay("198.51.100.1"); err != nil {
		t.Fatal(err)
	}
	ch := n.NewFaucetChallenge()
	nonce := SolveFaucetPoW(ch.Challenge, r.Address(), ch.Bits)
	claim := FaucetClaim{Address: r.Address(), Challenge: ch.Challenge, Nonce: nonce}
	if _, err := n.FaucetRequest(claim); !errors.Is(err, ErrFaucetCooldown) {
		t.Fatalf("want a cooldown refusal, got %v", err)
	}
	if _, spent := n.faucet.pow.spent[ch.Challenge]; spent {
		t.Fatal("a challenge refused on cooldown stayed spent")
	}
}

func TestFaucetDefaultsFollowTheNetwork(t *testing.T) {
	n, _ := faucetNode(t, Config{}) // regtest
	if n.FaucetPoWBits() != 0 || n.FaucetBudget() != FaucetUnlimited {
		t.Fatalf("regtest defaults: pow=%d budget=%d, want none", n.FaucetPoWBits(), n.FaucetBudget())
	}
	prev := core.NetworkName()
	if err := core.SetNetwork(core.TestNet); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = core.SetNetwork(prev) }()
	if n.FaucetPoWBits() != 20 || n.FaucetBudget() != 600*core.Coin {
		t.Fatalf("testnet defaults: pow=%d budget=%d", n.FaucetPoWBits(), n.FaucetBudget())
	}
	n.cfg.FaucetPoW = FaucetPoWOff
	if n.FaucetPoWBits() != 0 {
		t.Fatal("FaucetPoWOff did not switch the proof of work off")
	}
	n.cfg.FaucetPoW = 99
	if n.FaucetPoWBits() != maxFaucetPoWBits {
		t.Fatalf("difficulty not capped: %d", n.FaucetPoWBits())
	}
}
