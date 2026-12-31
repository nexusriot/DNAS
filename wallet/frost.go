package wallet

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"errors"
	"fmt"
	"math/big"
	"sort"
)

// FROST threshold Ed25519, RFC 9591 ciphersuite FROST(Ed25519, SHA-512).
//
// M of N participants produce one signature that verifies as an ordinary
// Ed25519 signature under the group public key. Consensus therefore needs no
// change: a FROST spend looks like any other single-key spend.
//
// Key generation here is the trusted-dealer construction in RFC 9591
// Appendix C. The dealer sees the group secret and must be trusted to delete
// it. Distributed key generation is out of scope.

const frostContext = "FROST-ED25519-SHA512-v1"

// FrostShare is one participant's secret share.
type FrostShare struct {
	ID     uint16 // identifier in 1..N
	Secret []byte // 32-byte little-endian scalar
	Public []byte // 32-byte public key of this share
}

// FrostGroup is the public information every participant holds.
type FrostGroup struct {
	Threshold    int
	PublicKey    []byte
	SharePubKeys map[uint16][]byte
}

// Address is the DNAS address of the group public key.
func (g FrostGroup) Address() string {
	return AddressFromPubKey(ed25519.PublicKey(g.PublicKey))
}

// FrostKeygen splits a fresh group key into n shares, any threshold of which
// can sign. The returned secret is the group secret; the dealer must not keep it.
func FrostKeygen(threshold, n int) (FrostGroup, []FrostShare, error) {
	if threshold < 1 || n < threshold || n > 255 {
		return FrostGroup{}, nil, errors.New("frost: need 1 <= threshold <= n <= 255")
	}
	secret, err := randomScalar()
	if err != nil {
		return FrostGroup{}, nil, err
	}
	coeffs := []*big.Int{secret}
	for i := 1; i < threshold; i++ {
		c, err := randomScalar()
		if err != nil {
			return FrostGroup{}, nil, err
		}
		coeffs = append(coeffs, c)
	}
	group := FrostGroup{
		Threshold:    threshold,
		PublicKey:    basePoint().scalarMult(secret).encode(),
		SharePubKeys: map[uint16][]byte{},
	}
	shares := make([]FrostShare, n)
	for i := 1; i <= n; i++ {
		y := polyEval(big.NewInt(int64(i)), coeffs)
		shares[i-1] = FrostShare{
			ID:     uint16(i),
			Secret: scalarBytes(y),
			Public: basePoint().scalarMult(y).encode(),
		}
		group.SharePubKeys[uint16(i)] = shares[i-1].Public
	}
	return group, shares, nil
}

func polyEval(x *big.Int, coeffs []*big.Int) *big.Int {
	// Horner, highest degree first.
	acc := big.NewInt(0)
	for i := len(coeffs) - 1; i >= 0; i-- {
		acc = scalarAdd(scalarMul(acc, x), coeffs[i])
	}
	return acc
}

// FrostNonce is the secret round-one state. It must be used once.
type FrostNonce struct {
	Hiding  []byte
	Binding []byte
}

// FrostCommit is the public round-one output.
type FrostCommit struct {
	ID      uint16
	Hiding  []byte
	Binding []byte
}

func frostH1(m []byte) *big.Int {
	sum := sha512.Sum512(append([]byte(frostContext+"rho"), m...))
	return scalarFromLE(sum[:])
}

func frostH3(m []byte) *big.Int {
	sum := sha512.Sum512(append([]byte(frostContext+"nonce"), m...))
	return scalarFromLE(sum[:])
}

func frostH4(m []byte) []byte {
	sum := sha512.Sum512(append([]byte(frostContext+"msg"), m...))
	return sum[:]
}

func frostH5(m []byte) []byte {
	sum := sha512.Sum512(append([]byte(frostContext+"com"), m...))
	return sum[:]
}

func nonceGenerate(secret []byte) ([]byte, error) {
	var rnd [32]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	return scalarBytes(frostH3(append(rnd[:], secret...))), nil
}

// FrostCommitRound runs round one for one share.
func FrostCommitRound(share FrostShare) (FrostNonce, FrostCommit, error) {
	hiding, err := nonceGenerate(share.Secret)
	if err != nil {
		return FrostNonce{}, FrostCommit{}, err
	}
	binding, err := nonceGenerate(share.Secret)
	if err != nil {
		return FrostNonce{}, FrostCommit{}, err
	}
	hs, _ := scalarCanonical(hiding)
	bs, _ := scalarCanonical(binding)
	return FrostNonce{Hiding: hiding, Binding: binding}, FrostCommit{
		ID:      share.ID,
		Hiding:  basePoint().scalarMult(hs).encode(),
		Binding: basePoint().scalarMult(bs).encode(),
	}, nil
}

func sortCommits(cs []FrostCommit) []FrostCommit {
	out := append([]FrostCommit(nil), cs...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func encodeCommitList(cs []FrostCommit) []byte {
	var b []byte
	for _, c := range cs {
		b = append(b, scalarBytes(big.NewInt(int64(c.ID)))...)
		b = append(b, c.Hiding...)
		b = append(b, c.Binding...)
	}
	return b
}

func bindingFactors(groupPub []byte, cs []FrostCommit, msg []byte) (map[uint16]*big.Int, error) {
	prefix := append([]byte{}, groupPub...)
	prefix = append(prefix, frostH4(msg)...)
	prefix = append(prefix, frostH5(encodeCommitList(cs))...)
	out := map[uint16]*big.Int{}
	for _, c := range cs {
		in := append(append([]byte{}, prefix...), scalarBytes(big.NewInt(int64(c.ID)))...)
		out[c.ID] = frostH1(in)
	}
	return out, nil
}

func groupCommitment(cs []FrostCommit, rho map[uint16]*big.Int) (*point, error) {
	acc := identity()
	for _, c := range cs {
		h, err := decodePoint(c.Hiding)
		if err != nil {
			return nil, err
		}
		b, err := decodePoint(c.Binding)
		if err != nil {
			return nil, err
		}
		acc = acc.add(h).add(b.scalarMult(rho[c.ID]))
	}
	if acc.isIdentity() {
		return nil, errors.New("frost: group commitment is the identity")
	}
	return acc, nil
}

func interpolating(ids []uint16, id uint16) (*big.Int, error) {
	num, den := big.NewInt(1), big.NewInt(1)
	found := false
	seen := map[uint16]bool{}
	for _, j := range ids {
		if seen[j] {
			return nil, errors.New("frost: duplicate participant")
		}
		seen[j] = true
		if j == id {
			found = true
			continue
		}
		num = scalarMul(num, big.NewInt(int64(j)))
		den = scalarMul(den, scalarSub(big.NewInt(int64(j)), big.NewInt(int64(id))))
	}
	if !found {
		return nil, errors.New("frost: participant is not in the signing set")
	}
	inv := scalarInv(den)
	if inv == nil {
		return nil, errors.New("frost: interpolating denominator is zero")
	}
	return scalarMul(num, inv), nil
}

func frostChallenge(R, pub, msg []byte) *big.Int {
	// H2 for Ed25519 is plain SHA-512, matching RFC 8032.
	in := append(append(append([]byte{}, R...), pub...), msg...)
	return hashToScalar(in)
}

// FrostSignRound runs round two and returns this participant's signature share.
func FrostSignRound(share FrostShare, group FrostGroup, nonce FrostNonce, msg []byte, commits []FrostCommit) ([]byte, error) {
	if len(commits) < group.Threshold {
		return nil, errors.New("frost: not enough commitments")
	}
	cs := sortCommits(commits)
	rho, err := bindingFactors(group.PublicKey, cs, msg)
	if err != nil {
		return nil, err
	}
	R, err := groupCommitment(cs, rho)
	if err != nil {
		return nil, err
	}
	ids := make([]uint16, len(cs))
	for i, c := range cs {
		ids[i] = c.ID
	}
	lambda, err := interpolating(ids, share.ID)
	if err != nil {
		return nil, err
	}
	challenge := frostChallenge(R.encode(), group.PublicKey, msg)
	hiding, err := scalarCanonical(nonce.Hiding)
	if err != nil {
		return nil, err
	}
	binding, err := scalarCanonical(nonce.Binding)
	if err != nil {
		return nil, err
	}
	sk, err := scalarCanonical(share.Secret)
	if err != nil {
		return nil, err
	}
	bf := rho[share.ID]
	if bf == nil {
		return nil, errors.New("frost: own commitment is missing")
	}
	// z = hiding + binding*rho + lambda*sk*challenge
	z := scalarAdd(hiding, scalarMul(binding, bf))
	z = scalarAdd(z, scalarMul(scalarMul(lambda, sk), challenge))
	return scalarBytes(z), nil
}

// FrostAggregate combines signature shares into a 64-byte Ed25519 signature.
func FrostAggregate(group FrostGroup, msg []byte, commits []FrostCommit, shares map[uint16][]byte) ([]byte, error) {
	cs := sortCommits(commits)
	rho, err := bindingFactors(group.PublicKey, cs, msg)
	if err != nil {
		return nil, err
	}
	R, err := groupCommitment(cs, rho)
	if err != nil {
		return nil, err
	}
	z := big.NewInt(0)
	for _, c := range cs {
		raw, ok := shares[c.ID]
		if !ok {
			return nil, fmt.Errorf("frost: missing share %d", c.ID)
		}
		s, err := scalarCanonical(raw)
		if err != nil {
			return nil, err
		}
		z = scalarAdd(z, s)
	}
	sig := append(R.encode(), scalarBytes(z)...)
	if !ed25519.Verify(ed25519.PublicKey(group.PublicKey), msg, sig) {
		return nil, errors.New("frost: aggregate signature did not verify")
	}
	return sig, nil
}

// FrostSignLocal runs both rounds for a threshold of shares held in one place.
// It is the CLI path for an operator who holds the quorum; the shares never
// have to leave the machine, and the result is an ordinary signature.
func FrostSignLocal(group FrostGroup, shares []FrostShare, msg []byte) ([]byte, error) {
	if len(shares) < group.Threshold {
		return nil, errors.New("frost: not enough shares to sign")
	}
	shares = shares[:group.Threshold]
	nonces := map[uint16]FrostNonce{}
	var commits []FrostCommit
	for _, sh := range shares {
		n, c, err := FrostCommitRound(sh)
		if err != nil {
			return nil, err
		}
		nonces[sh.ID] = n
		commits = append(commits, c)
	}
	sigShares := map[uint16][]byte{}
	for _, sh := range shares {
		z, err := FrostSignRound(sh, group, nonces[sh.ID], msg, commits)
		if err != nil {
			return nil, err
		}
		sigShares[sh.ID] = z
	}
	return FrostAggregate(group, msg, commits, sigShares)
}
