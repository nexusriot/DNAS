package wallet

import (
	"crypto/rand"
	"crypto/sha512"
	"errors"
	"math/big"
)

// Edwards25519 group arithmetic.
//
// The standard library signs and verifies Ed25519, but it does not export the
// curve operations FROST, Pedersen commitments and stealth addresses need:
// adding points, multiplying by an arbitrary scalar, and decoding a public
// key back to a point. This file is that missing piece. It is not a second
// signature scheme — a signature produced here is an ordinary Ed25519
// signature, verified by crypto/ed25519.

var (
	feP  *big.Int // 2^255 - 19
	feD  *big.Int // curve d
	feD2 *big.Int // 2*d
	scL  *big.Int // group order
	sqrtM1 *big.Int
)

func init() {
	feP = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))
	// d = -121665/121666 mod p
	inv := new(big.Int).ModInverse(big.NewInt(121666), feP)
	feD = new(big.Int).Mul(big.NewInt(-121665), inv)
	feD.Mod(feD, feP)
	feD2 = new(big.Int).Add(feD, feD)
	feD2.Mod(feD2, feP)
	scL, _ = new(big.Int).SetString("1000000000000000000000000000000014def9dea2f79cd65812631a5cf5d3ed", 16)
	// sqrt(-1) = 2^((p-1)/4) mod p
	exp := new(big.Int).Rsh(new(big.Int).Sub(feP, big.NewInt(1)), 2)
	sqrtM1 = new(big.Int).Exp(big.NewInt(2), exp, feP)
}

func fe(x *big.Int) *big.Int { return new(big.Int).Mod(x, feP) }

func feAdd(a, b *big.Int) *big.Int { return fe(new(big.Int).Add(a, b)) }
func feSub(a, b *big.Int) *big.Int { return fe(new(big.Int).Sub(a, b)) }
func feMul(a, b *big.Int) *big.Int { return fe(new(big.Int).Mul(a, b)) }
func feSq(a *big.Int) *big.Int     { return feMul(a, a) }
func feNeg(a *big.Int) *big.Int    { return fe(new(big.Int).Neg(a)) }

func feInv(a *big.Int) *big.Int {
	return new(big.Int).Exp(a, new(big.Int).Sub(feP, big.NewInt(2)), feP)
}

// feSqrt returns a square root of a, or false if a is not a square.
func feSqrt(a *big.Int) (*big.Int, bool) {
	// p ≡ 5 (mod 8): candidate = a^((p+3)/8)
	exp := new(big.Int).Add(feP, big.NewInt(3))
	exp.Rsh(exp, 3)
	x := new(big.Int).Exp(a, exp, feP)
	if feSq(x).Cmp(fe(a)) == 0 {
		return x, true
	}
	x.Mul(x, sqrtM1)
	x.Mod(x, feP)
	if feSq(x).Cmp(fe(a)) == 0 {
		return x, true
	}
	return nil, false
}

// point is an edwards25519 point in extended coordinates (X:Y:Z:T).
type point struct{ X, Y, Z, T *big.Int }

func identity() *point {
	return &point{X: big.NewInt(0), Y: big.NewInt(1), Z: big.NewInt(1), T: big.NewInt(0)}
}

func (p *point) clone() *point {
	return &point{X: new(big.Int).Set(p.X), Y: new(big.Int).Set(p.Y), Z: new(big.Int).Set(p.Z), T: new(big.Int).Set(p.T)}
}

func (p *point) isIdentity() bool {
	// X/Z == 0 and Y/Z == 1
	return new(big.Int).Mod(p.X, feP).Sign() == 0 &&
		feSub(p.Y, p.Z).Sign() == 0
}

func (p *point) neg() *point {
	return &point{X: feNeg(p.X), Y: new(big.Int).Set(p.Y), Z: new(big.Int).Set(p.Z), T: feNeg(p.T)}
}

// add is the Hisil–Wong–Carter–Dawson complete addition for a = -1.
func (p *point) add(q *point) *point {
	a := feMul(feSub(p.Y, p.X), feSub(q.Y, q.X))
	b := feMul(feAdd(p.Y, p.X), feAdd(q.Y, q.X))
	c := feMul(feMul(p.T, feD2), q.T)
	d := feMul(feMul(p.Z, big.NewInt(2)), q.Z)
	e := feSub(b, a)
	f := feSub(d, c)
	g := feAdd(d, c)
	h := feAdd(b, a)
	return &point{X: feMul(e, f), Y: feMul(g, h), Z: feMul(f, g), T: feMul(e, h)}
}

func (p *point) double() *point { return p.add(p) }

// scalarMult returns [s]P. s is reduced mod L.
func (p *point) scalarMult(s *big.Int) *point {
	k := new(big.Int).Mod(s, scL)
	r := identity()
	q := p.clone()
	for i := 0; i < k.BitLen(); i++ {
		if k.Bit(i) == 1 {
			r = r.add(q)
		}
		q = q.double()
	}
	return r
}

func basePoint() *point {
	// RFC 8032 base point.
	y, _ := new(big.Int).SetString("46316835694926478169428394003475163141307993866256225615783033603165251855960", 10)
	x, _ := new(big.Int).SetString("15112221349535400772501151409588531511454012693041857206046113283949847762202", 10)
	return &point{X: x, Y: y, Z: big.NewInt(1), T: feMul(x, y)}
}

func (p *point) affine() (x, y *big.Int) {
	zinv := feInv(p.Z)
	return feMul(p.X, zinv), feMul(p.Y, zinv)
}

// encode is the 32-byte RFC 8032 encoding of p.
func (p *point) encode() []byte {
	x, y := p.affine()
	var out [32]byte
	yb := y.FillBytes(make([]byte, 32))
	// little-endian
	for i := 0; i < 32; i++ {
		out[i] = yb[31-i]
	}
	if x.Bit(0) == 1 {
		out[31] |= 0x80
	}
	return out[:]
}

// decodePoint parses a 32-byte encoding. It rejects a non-canonical y, a
// point that is not on the curve, the identity, and any point outside the
// prime-order subgroup.
func decodePoint(b []byte) (*point, error) {
	if len(b) != 32 {
		return nil, errors.New("edwards25519: point must be 32 bytes")
	}
	var le [32]byte
	copy(le[:], b)
	sign := le[31] >> 7
	le[31] &= 0x7f
	y := new(big.Int).SetBytes(reverse32(le[:]))
	if y.Cmp(feP) >= 0 {
		return nil, errors.New("edwards25519: non-canonical y")
	}
	y2 := feSq(y)
	u := feSub(y2, big.NewInt(1))
	v := feAdd(feMul(feD, y2), big.NewInt(1))
	x2 := feMul(u, feInv(v))
	x, ok := feSqrt(x2)
	if !ok {
		return nil, errors.New("edwards25519: not on the curve")
	}
	if x.Sign() == 0 && sign == 1 {
		return nil, errors.New("edwards25519: invalid sign")
	}
	if byte(x.Bit(0)) != sign {
		x = feNeg(x)
	}
	p := &point{X: x, Y: y, Z: big.NewInt(1), T: feMul(x, y)}
	if p.isIdentity() {
		return nil, errors.New("edwards25519: identity point")
	}
	// Prime-order subgroup: [L]P must be the identity.
	if !p.scalarMult(scL).isIdentity() {
		return nil, errors.New("edwards25519: point is not in the prime-order subgroup")
	}
	return p, nil
}

func reverse32(b []byte) []byte {
	out := make([]byte, 32)
	for i := 0; i < 32; i++ {
		out[i] = b[31-i]
	}
	return out
}

// scalarFromLE reduces a little-endian integer mod L.
func scalarFromLE(b []byte) *big.Int {
	return new(big.Int).Mod(new(big.Int).SetBytes(reverseCopy(b)), scL)
}

func reverseCopy(b []byte) []byte {
	out := make([]byte, len(b))
	for i := range b {
		out[i] = b[len(b)-1-i]
	}
	return out
}

// scalarBytes encodes s as 32 little-endian bytes. s must already be in [0, L).
func scalarBytes(s *big.Int) []byte {
	s = new(big.Int).Mod(s, scL)
	be := s.FillBytes(make([]byte, 32))
	return reverseCopy(be)
}

// scalarCanonical reports whether b is a 32-byte little-endian integer in [0, L)
// with the top three bits clear, which is what FROST DeserializeScalar requires.
func scalarCanonical(b []byte) (*big.Int, error) {
	if len(b) != 32 {
		return nil, errors.New("scalar must be 32 bytes")
	}
	if b[31]&0xe0 != 0 {
		return nil, errors.New("scalar has high bits set")
	}
	s := new(big.Int).SetBytes(reverseCopy(b))
	if s.Cmp(scL) >= 0 {
		return nil, errors.New("scalar is not reduced")
	}
	return s, nil
}

func scalarAdd(a, b *big.Int) *big.Int { return new(big.Int).Mod(new(big.Int).Add(a, b), scL) }
func scalarMul(a, b *big.Int) *big.Int { return new(big.Int).Mod(new(big.Int).Mul(a, b), scL) }
func scalarSub(a, b *big.Int) *big.Int { return new(big.Int).Mod(new(big.Int).Sub(a, b), scL) }

func scalarInv(a *big.Int) *big.Int {
	return new(big.Int).ModInverse(new(big.Int).Mod(a, scL), scL)
}

func randomScalar() (*big.Int, error) {
	var b [64]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	s := scalarFromLE(b[:])
	if s.Sign() == 0 {
		return randomScalar()
	}
	return s, nil
}

// hashToScalar is SHA-512(msg) interpreted as a little-endian integer mod L.
func hashToScalar(msg []byte) *big.Int {
	sum := sha512.Sum512(msg)
	return scalarFromLE(sum[:])
}

// hashToPoint maps a domain string to a prime-order point by try-and-increment.
func hashToPoint(domain string) *point {
	for i := 0; i < 256; i++ {
		sum := sha512.Sum512([]byte(domain + string([]byte{byte(i)})))
		sum[31] &= 0x7f
		p, err := decodePoint(sum[:32])
		if err == nil {
			return p
		}
	}
	panic("edwards25519: hash-to-point failed")
}

// clampedSecret is the Ed25519 secret scalar and nonce prefix derived from a seed.
func clampedSecret(seed []byte) (scalar *big.Int, prefix []byte) {
	h := sha512.Sum512(seed)
	h[0] &= 248
	h[31] &= 127
	h[31] |= 64
	return scalarFromLE(h[:32]), append([]byte(nil), h[32:]...)
}

// SignScalar signs msg with a raw secret scalar. prefix is the nonce key; when
// it is nil a domain-separated prefix is derived from the scalar, which is what
// a one-time stealth key has instead of a seed. The result verifies with
// crypto/ed25519.
func SignScalar(scalar *big.Int, pub, msg, prefix []byte) []byte {
	if prefix == nil {
		sum := sha512.Sum512(append([]byte("dnas-otk-nonce"), scalarBytes(scalar)...))
		prefix = sum[:]
	}
	rHash := sha512.New()
	rHash.Write(prefix)
	rHash.Write(msg)
	r := scalarFromLE(rHash.Sum(nil))
	R := basePoint().scalarMult(r).encode()
	kHash := sha512.New()
	kHash.Write(R)
	kHash.Write(pub)
	kHash.Write(msg)
	k := scalarFromLE(kHash.Sum(nil))
	s := scalarAdd(r, scalarMul(k, scalar))
	return append(R, scalarBytes(s)...)
}
