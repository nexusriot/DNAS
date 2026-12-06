package node

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// A faucet gives coin away on request. It is what makes a throwaway network
// usable by someone other than whoever mined it: without one, joining a testnet
// means asking a stranger for coin, and every demo starts by mining.
//
// It is refused outright on mainnet — not by policy but by the network
// definition (core.NetworkParams.Faucet), so no flag, config key or API call can
// turn a real chain into a free one. On a network that does allow it, it is still
// off unless the operator asks for it, since it spends the node's own wallet.
//
// The coin is worthless by construction, but a public faucet still has to
// survive being found: one script that drains it in a minute leaves the testnet
// useless to everybody else until the operator mines it full again. A per-IP
// cooldown alone does not stop that — addresses are free, and one client often
// controls a whole /24 or /48. So a payout must clear four independent limits,
// each costing an abuser something different:
//
//   - a per-recipient cooldown (one payout per address per window);
//   - a per-requester cooldown keyed by NETWORK PREFIX (IPv4 /24, IPv6 /48)
//     rather than exact address, so renumbering inside one's own allocation buys
//     nothing;
//   - a hashcash proof of work bound to the recipient and to a single-use,
//     expiring challenge from this node (faucetpow.go), which prices every
//     request in CPU and cannot be precomputed or replayed;
//   - a global hourly budget across all requesters, so even a distributed
//     abuser takes at most that much before everyone is told to wait.

const (
	// DefaultFaucetAmount is what one request pays out when the operator sets no
	// amount: enough to make a handful of transactions, not enough to matter.
	DefaultFaucetAmount = 10 * core.Coin
	// DefaultFaucetCooldown is how long a recipient (and a requester) must wait
	// between payouts.
	DefaultFaucetCooldown = 60 * time.Second
	// maxFaucetKeys bounds the cooldown ledger, so a stream of distinct requesters
	// cannot grow it without limit. Expired entries are swept on each request; this
	// caps what a burst can hold at once.
	maxFaucetKeys = 10_000
	// faucetBudgetWindow is the period the budget is expressed over: the bucket
	// holds at most one window's worth and refills continuously across it.
	faucetBudgetWindow = time.Hour
)

// FaucetPoWOff is the Config.FaucetPoW value that switches the proof of work off
// on a network that would otherwise require it. Zero means "the network's
// default", so a Config that never mentions it behaves like the network.
const FaucetPoWOff = -1

// FaucetUnlimited is the Config.FaucetBudget value for "no hourly ceiling".
const FaucetUnlimited = ^uint64(0)

// ErrFaucetCooldown, ErrFaucetBudget and ErrFaucetPoW classify a refused faucet
// request, so the API can tell "come back later" from "your request is wrong".
var (
	ErrFaucetCooldown = errors.New("faucet cooldown")
	ErrFaucetBudget   = errors.New("faucet budget exhausted")
	ErrFaucetPoW      = errors.New("faucet proof of work")
)

// FaucetWaitError is a refusal that clears by itself after Wait.
type FaucetWaitError struct {
	Kind error // ErrFaucetCooldown or ErrFaucetBudget
	Wait time.Duration
}

func (e *FaucetWaitError) Error() string {
	return fmt.Sprintf("%v: try again in %s", e.Kind, e.Wait.Round(time.Second))
}

func (e *FaucetWaitError) Unwrap() error { return e.Kind }

// faucet tracks when each recipient and requester was last paid, the hourly
// budget, and the proof-of-work challenges it has issued and seen spent.
type faucet struct {
	mu   sync.Mutex
	last map[string]time.Time

	// The global budget: a token bucket in base units.
	budgetTokens float64
	budgetAt     time.Time
	budgetInit   bool

	pow *faucetPoW
}

func newFaucet() *faucet { return &faucet{last: map[string]time.Time{}, pow: newFaucetPoW()} }

// limited reports whether a budget value is an actual ceiling.
func limited(budget uint64) bool { return budget != 0 && budget != FaucetUnlimited }

// refillLocked brings the budget bucket up to `now`. f.mu held.
func (f *faucet) refillLocked(budget uint64, now time.Time) {
	capacity := float64(budget)
	if !f.budgetInit {
		f.budgetTokens, f.budgetAt, f.budgetInit = capacity, now, true
		return
	}
	if dt := now.Sub(f.budgetAt).Seconds(); dt > 0 {
		f.budgetTokens += dt * capacity / faucetBudgetWindow.Seconds()
		f.budgetAt = now
	}
	if f.budgetTokens > capacity {
		f.budgetTokens = capacity
	}
}

// claim reserves a payout of amount for every key at `now`, against both the
// cooldowns and the budget (capacity per faucetBudgetWindow). Either everything
// is stamped or nothing is, so a refused request extends nobody's cooldown and
// spends nobody's budget.
func (f *faucet) claim(keys []string, cooldown time.Duration, amount, budget uint64, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, t := range f.last { // sweep expired entries so the ledger stays bounded
		if now.Sub(t) >= cooldown {
			delete(f.last, k)
		}
	}
	for _, k := range keys {
		if t, ok := f.last[k]; ok {
			if wait := cooldown - now.Sub(t); wait > 0 {
				return &FaucetWaitError{Kind: ErrFaucetCooldown, Wait: wait}
			}
		}
	}
	if len(f.last)+len(keys) > maxFaucetKeys {
		return &FaucetWaitError{Kind: ErrFaucetCooldown, Wait: cooldown}
	}
	if limited(budget) {
		f.refillLocked(budget, now)
		if f.budgetTokens < float64(amount) {
			rate := float64(budget) / faucetBudgetWindow.Seconds()
			wait := time.Duration((float64(amount) - f.budgetTokens) / rate * float64(time.Second))
			return &FaucetWaitError{Kind: ErrFaucetBudget, Wait: wait}
		}
		f.budgetTokens -= float64(amount)
	}
	for _, k := range keys {
		f.last[k] = now
	}
	return nil
}

// release undoes a claim whose payout then failed (the transaction was refused),
// so nobody is charged a cooldown or budget for nothing.
func (f *faucet) release(keys []string, amount, budget uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range keys {
		delete(f.last, k)
	}
	if limited(budget) && f.budgetInit {
		f.budgetTokens += float64(amount)
		if f.budgetTokens > float64(budget) {
			f.budgetTokens = float64(budget)
		}
	}
}

// budgetLeft reports what the bucket holds at `now`, or FaucetUnlimited.
func (f *faucet) budgetLeft(budget uint64, now time.Time) uint64 {
	if !limited(budget) {
		return FaucetUnlimited
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refillLocked(budget, now)
	return uint64(f.budgetTokens)
}

// FaucetRequesterKey is the identity a requester's cooldown is kept under: the
// network prefix of its IP — the /24 of an IPv4 address, the /48 of an IPv6 one
// — since whoever holds one address of those typically holds them all. Anything
// that is not an IP (a test label, an empty string) is used as it is.
func FaucetRequesterKey(ip string) string {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return ip
	}
	if v4 := parsed.To4(); v4 != nil {
		return v4.Mask(net.CIDRMask(24, 32)).String() + "/24"
	}
	return parsed.Mask(net.CIDRMask(48, 128)).String() + "/48"
}

// FaucetEnabled reports whether this node will hand out coin: the operator asked
// for it, the network allows it, and the node has a wallet to pay from.
func (n *Node) FaucetEnabled() bool {
	return n.cfg.Faucet && core.Network().Faucet && n.wallet != nil
}

// FaucetAmount is what one request pays out.
func (n *Node) FaucetAmount() uint64 {
	if n.cfg.FaucetAmount > 0 {
		return n.cfg.FaucetAmount
	}
	return DefaultFaucetAmount
}

// FaucetCooldown is how long between payouts to the same recipient or requester.
func (n *Node) FaucetCooldown() time.Duration {
	if n.cfg.FaucetCooldown > 0 {
		return n.cfg.FaucetCooldown
	}
	return DefaultFaucetCooldown
}

// FaucetPoWBits is the proof of work a request must carry: the operator's
// setting, else the network's default (0 = none).
func (n *Node) FaucetPoWBits() int {
	switch {
	case n.cfg.FaucetPoW == FaucetPoWOff:
		return 0
	case n.cfg.FaucetPoW > 0:
		return min(n.cfg.FaucetPoW, maxFaucetPoWBits)
	}
	return core.Network().FaucetPoWBits
}

// FaucetBudget is the most the faucet pays out per hour across all requesters,
// in base units; FaucetUnlimited means no ceiling.
func (n *Node) FaucetBudget() uint64 {
	if n.cfg.FaucetBudget > 0 {
		return n.cfg.FaucetBudget
	}
	if b := core.Network().FaucetBudget; b > 0 {
		return b
	}
	return FaucetUnlimited
}

// FaucetBudgetLeft is what the faucet could still pay out right now under its
// hourly budget (FaucetUnlimited when there is none).
func (n *Node) FaucetBudgetLeft() uint64 {
	return n.faucet.budgetLeft(n.FaucetBudget(), time.Now())
}

// FaucetChallenge is a proof-of-work puzzle to solve before asking for coin:
// find a Nonce such that sha256(Challenge || address || Nonce) starts with Bits
// zero bits. Bits 0 means no work is required and any challenge will do.
type FaucetChallenge struct {
	Challenge string `json:"challenge"`
	Bits      int    `json:"bits"`
	Expires   int64  `json:"expires"` // unix seconds
}

// NewFaucetChallenge issues a fresh challenge at the node's current difficulty.
func (n *Node) NewFaucetChallenge() FaucetChallenge {
	bits := n.FaucetPoWBits()
	c, exp := n.faucet.pow.issue(bits, time.Now())
	return FaucetChallenge{Challenge: c, Bits: bits, Expires: exp.Unix()}
}

// FaucetClaim is one request for coin.
type FaucetClaim struct {
	Address string
	// Requester identifies who asked (the API passes the client's IP); its
	// network prefix shares the recipient's cooldown. Empty means only the
	// recipient is rate-limited.
	Requester string
	// Challenge and Nonce are the proof of work, required when FaucetPoWBits > 0.
	Challenge string
	Nonce     string
}

// Faucet pays the faucet amount to addr from the node's wallet and broadcasts
// the transaction, returning it. It carries no proof of work, so it only gets
// through on a node that requires none.
func (n *Node) Faucet(addr string) (core.Transaction, error) { return n.FaucetFor(addr, "") }

// FaucetFor is Faucet with an explicit requester identity for rate limiting.
func (n *Node) FaucetFor(addr, requester string) (core.Transaction, error) {
	return n.FaucetRequest(FaucetClaim{Address: addr, Requester: requester})
}

// FaucetRequest checks a claim against every limit and, if it clears them all,
// pays it and broadcasts the transaction.
func (n *Node) FaucetRequest(c FaucetClaim) (core.Transaction, error) {
	if !core.Network().Faucet {
		return core.Transaction{}, fmt.Errorf("the faucet is not available on %s", core.NetworkName())
	}
	if !n.cfg.Faucet {
		return core.Transaction{}, errors.New("the faucet is disabled on this node")
	}
	if n.wallet == nil {
		return core.Transaction{}, errors.New("node has no wallet to pay from")
	}
	addr := c.Address
	if err := wallet.ValidateAddress(addr); err != nil {
		return core.Transaction{}, fmt.Errorf("invalid address: %w", err)
	}
	if addr == n.wallet.Address() {
		return core.Transaction{}, errors.New("the faucet cannot pay itself")
	}

	amount := n.FaucetAmount()
	fee := n.faucetFee()
	if have := n.chain.SpendableBalance(n.wallet.Address()); have < amount+fee {
		return core.Transaction{}, fmt.Errorf("faucet is dry: %s spendable, %s needed",
			core.FormatAmount(have), core.FormatAmount(amount+fee))
	}

	// The proof of work is checked (and its challenge spent) before any
	// cooldown or budget is touched, so an unsolved request costs the faucet a
	// hash and nothing else.
	spent := false
	if bits := n.FaucetPoWBits(); bits > 0 {
		if err := n.faucet.pow.redeem(c.Challenge, addr, c.Nonce, bits, time.Now()); err != nil {
			return core.Transaction{}, err
		}
		spent = true
	}
	// A claim refused for a reason that is not the solver's fault hands the
	// challenge back, so the work is not wasted. It is still single-use: only a
	// PAID claim keeps it spent.
	unspend := func() {
		if spent {
			n.faucet.pow.unspend(c.Challenge)
		}
	}

	keys := []string{"addr:" + addr}
	if c.Requester != "" {
		keys = append(keys, "who:"+FaucetRequesterKey(c.Requester))
	}
	budget := n.FaucetBudget()
	if err := n.faucet.claim(keys, n.FaucetCooldown(), amount, budget, time.Now()); err != nil {
		unspend()
		return core.Transaction{}, err
	}

	tx := core.Transaction{
		From:   n.wallet.Address(),
		To:     addr,
		Amount: amount,
		Fee:    fee,
		Nonce:  n.NextNonce(n.wallet.Address()),
		Memo:   "faucet",
	}
	if err := tx.Sign(n.wallet); err != nil {
		n.faucet.release(keys, amount, budget)
		unspend()
		return core.Transaction{}, err
	}
	if err := n.SubmitTx(tx); err != nil {
		n.faucet.release(keys, amount, budget)
		unspend()
		return core.Transaction{}, err
	}
	return tx, nil
}

// faucetFeeBudget is the transaction size (in bytes) the faucet budgets its fee
// for. A faucet payment is a plain transfer well under this, so the fee clears
// the per-byte rate with room to spare.
const faucetFeeBudget = 500

// faucetFee is what a payout pays. It budgets against the HIGHER of the
// consensus base fee and this node's own relay floor: the two move
// independently — the base fee decays toward MinBaseFee on an idle chain while
// the relay floor stays at its configured base and climbs with mempool occupancy
// — so pricing off the base fee alone produces a transaction the node's own
// mempool then refuses to relay.
func (n *Node) faucetFee() uint64 {
	rate := n.chain.NextBaseFee()
	if floor := n.mempool.MinFee(); floor > rate {
		rate = floor
	}
	return rate * faucetFeeBudget
}
