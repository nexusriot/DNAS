package node

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/bits"
	"sync"
	"time"
)

// The faucet's proof of work: hashcash over a challenge this node issued.
//
// A request has to show a nonce such that
//
//	sha256(challenge || address || nonce)
//
// begins with `bits` zero bits (the three parts concatenated as the strings the
// client sent — hex challenge, bech32 address, nonce — so a browser can compute
// it with nothing but crypto.subtle). What each part buys:
//
//   - the CHALLENGE comes from this node, carries its own expiry, and is
//     authenticated with a per-process secret, so work cannot be done ahead of
//     time or against a challenge someone made up. It is stateless to issue —
//     handing them out costs no memory — and remembered only once SPENT, until
//     it expires, so one solution pays once;
//   - the ADDRESS is inside the hash, so a solution for one recipient is
//     worthless for another and cannot be stolen off the wire and redirected.
//
// At the testnet default of 20 bits a request costs about a million hashes:
// well under a second for the CLI, a few seconds in a browser, and an hour of
// one core buys a few thousand — which the hourly budget caps anyway.

const (
	// faucetChallengeTTL is how long a challenge may be solved and redeemed in.
	faucetChallengeTTL = 10 * time.Minute
	// maxFaucetPoWBits caps the difficulty an operator can ask for: past this a
	// browser would effectively never finish.
	maxFaucetPoWBits = 32
	// maxFaucetSpent bounds the spent-challenge set. Entries leave as their
	// challenges expire; at the cap a redemption is refused (as "busy") rather
	// than letting the set grow, since each entry was paid for with real work.
	maxFaucetSpent = 100_000
	// maxFaucetNonce bounds the nonce a client may send.
	maxFaucetNonce = 64

	challengeRandLen = 16
	challengeMACLen  = 16
	challengeLen     = 8 + 1 + challengeRandLen + challengeMACLen // expiry, bits, random, mac
)

// faucetPoW issues and redeems challenges.
type faucetPoW struct {
	secret [32]byte

	mu    sync.Mutex
	spent map[string]time.Time // challenge -> its expiry
}

func newFaucetPoW() *faucetPoW {
	p := &faucetPoW{spent: map[string]time.Time{}}
	if _, err := rand.Read(p.secret[:]); err != nil {
		panic("faucet: no randomness for the challenge secret: " + err.Error())
	}
	return p
}

func (p *faucetPoW) mac(body []byte) []byte {
	m := hmac.New(sha256.New, p.secret[:])
	m.Write(body)
	return m.Sum(nil)[:challengeMACLen]
}

// issue returns a fresh hex challenge for the given difficulty and its expiry.
func (p *faucetPoW) issue(bits int, now time.Time) (string, time.Time) {
	exp := now.Add(faucetChallengeTTL).Truncate(time.Second)
	body := make([]byte, 0, challengeLen)
	body = binary.BigEndian.AppendUint64(body, uint64(exp.Unix()))
	body = append(body, byte(bits))
	var r [challengeRandLen]byte
	if _, err := rand.Read(r[:]); err != nil {
		panic("faucet: no randomness for a challenge: " + err.Error())
	}
	body = append(body, r[:]...)
	body = append(body, p.mac(body)...)
	return hex.EncodeToString(body), exp
}

// open checks a challenge's authenticity and expiry, returning its expiry.
func (p *faucetPoW) open(challenge string, now time.Time) (time.Time, error) {
	raw, err := hex.DecodeString(challenge)
	if err != nil || len(raw) != challengeLen {
		return time.Time{}, fmt.Errorf("%w: malformed challenge (fetch one from /faucet/challenge)", ErrFaucetPoW)
	}
	body, tag := raw[:challengeLen-challengeMACLen], raw[challengeLen-challengeMACLen:]
	if subtle.ConstantTimeCompare(tag, p.mac(body)) != 1 {
		return time.Time{}, fmt.Errorf("%w: challenge was not issued by this node", ErrFaucetPoW)
	}
	exp := time.Unix(int64(binary.BigEndian.Uint64(body[:8])), 0)
	if !now.Before(exp) {
		return time.Time{}, fmt.Errorf("%w: challenge expired; fetch a new one", ErrFaucetPoW)
	}
	return exp, nil
}

// powDigest is the hash a solution is judged by.
func powDigest(challenge, address, nonce string) [32]byte {
	return sha256.Sum256([]byte(challenge + address + nonce))
}

// leadingZeroBits counts the zero bits at the front of a digest.
func leadingZeroBits(d [32]byte) int {
	n := 0
	for _, b := range d {
		if b == 0 {
			n += 8
			continue
		}
		return n + bits.LeadingZeros8(b)
	}
	return n
}

// SolveFaucetPoW grinds a nonce for challenge and address at the given
// difficulty. It is what the CLI does; a browser does the same in JavaScript.
func SolveFaucetPoW(challenge, address string, bits int) string {
	if bits <= 0 {
		return "0"
	}
	for i := uint64(0); ; i++ {
		nonce := fmt.Sprintf("%x", i)
		if leadingZeroBits(powDigest(challenge, address, nonce)) >= bits {
			return nonce
		}
	}
}

// redeem checks a solution and marks its challenge spent. It fails if the
// challenge is forged, expired or already spent, or if the work falls short.
func (p *faucetPoW) redeem(challenge, address, nonce string, bits int, now time.Time) error {
	if challenge == "" || nonce == "" {
		return fmt.Errorf("%w required: GET /faucet/challenge, then send challenge and nonce "+
			"such that sha256(challenge+address+nonce) has %d leading zero bits", ErrFaucetPoW, bits)
	}
	if len(nonce) > maxFaucetNonce {
		return fmt.Errorf("%w: nonce longer than %d characters", ErrFaucetPoW, maxFaucetNonce)
	}
	exp, err := p.open(challenge, now)
	if err != nil {
		return err
	}
	if got := leadingZeroBits(powDigest(challenge, address, nonce)); got < bits {
		return fmt.Errorf("%w: solution has %d leading zero bits, %d required "+
			"(was it solved for this address?)", ErrFaucetPoW, got, bits)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, dup := p.spent[challenge]; dup {
		return fmt.Errorf("%w: challenge already used; fetch a new one", ErrFaucetPoW)
	}
	if len(p.spent) >= maxFaucetSpent {
		for c, e := range p.spent {
			if !now.Before(e) {
				delete(p.spent, c)
			}
		}
		if len(p.spent) >= maxFaucetSpent {
			return &FaucetWaitError{Kind: ErrFaucetBudget, Wait: faucetChallengeTTL}
		}
	}
	p.spent[challenge] = exp
	return nil
}

// unspend returns a challenge whose claim was refused for a reason that was
// not the solver's doing (a cooldown, the budget, a full mempool).
func (p *faucetPoW) unspend(challenge string) {
	p.mu.Lock()
	delete(p.spent, challenge)
	p.mu.Unlock()
}
