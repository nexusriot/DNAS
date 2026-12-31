package wallet

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
)

// Pedersen commitments and 64-bit range proofs on edwards25519.
//
// A commitment is C = v*H + r*G, with H a second generator nobody knows the
// discrete log of. The value is hidden, and two commitments add, so a
// confidential transfer can prove that the sender's remaining balance plus
// the output equals the previous balance without revealing any of the three.
//
// A range proof shows v is in [0, 2^64) — without it a negative value would
// be a credit, and the adder would mint coin.

var pedersenH *point

func init() {
	// After edwards25519.init has set the field constants.
	pedersenH = hashToPoint("dnas-pedersen-H")
}

const (
	rangeBits      = 64
	rangeProofSize = rangeBits*32 + rangeBits*160 + 64 // bit commitments, OR proofs, linking schnorr
)

// Opening is the secret behind a commitment: the value and the blinding factor.
type Opening struct {
	Value uint64
	Blind []byte // 32-byte little-endian scalar
}

// Commit returns the 32-byte Pedersen commitment to o.
func Commit(o Opening) ([]byte, error) {
	r, err := scalarCanonical(o.Blind)
	if err != nil {
		// Allow a freshly generated blinding that happens to have high bits
		// set by reducing it — callers that pass Commit's own output get a
		// canonical scalar, and a wallet that stored an unreduced one still
		// opens.
		if len(o.Blind) != 32 {
			return nil, err
		}
		r = scalarFromLE(o.Blind)
	}
	c := pedersenH.scalarMult(new(big.Int).SetUint64(o.Value)).add(basePoint().scalarMult(r))
	return c.encodeAllowIdentity(), nil
}

func (p *point) encodeAllowIdentity() []byte {
	if p.isIdentity() {
		return identity().encode()
	}
	return p.encode()
}

// decodeCommit accepts a commitment, including the identity (a zero balance
// with a zero blinding).
func decodeCommit(b []byte) (*point, error) {
	if len(b) != 32 {
		return nil, errors.New("commitment must be 32 bytes")
	}
	if bytesEqual(b, identity().encode()) {
		return identity(), nil
	}
	return decodePoint(b)
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := range a {
		v |= a[i] ^ b[i]
	}
	return v == 0
}

// AddBlind returns a+b mod L, as 32 little-endian bytes.
func AddBlind(a, b []byte) []byte {
	return scalarBytes(scalarAdd(scalarFromLE(a), scalarFromLE(b)))
}

// SubBlind returns a-b mod L, as 32 little-endian bytes.
func SubBlind(a, b []byte) []byte {
	return scalarBytes(scalarSub(scalarFromLE(a), scalarFromLE(b)))
}

// NewBlind returns a random 32-byte blinding factor.
func NewBlind() ([]byte, error) {
	s, err := randomScalar()
	if err != nil {
		return nil, err
	}
	return scalarBytes(s), nil
}

// AddCommit returns C1+C2.
func AddCommit(a, b []byte) ([]byte, error) {
	pa, err := decodeCommit(a)
	if err != nil {
		return nil, err
	}
	pb, err := decodeCommit(b)
	if err != nil {
		return nil, err
	}
	return pa.add(pb).encodeAllowIdentity(), nil
}

// SubCommit returns C1-C2.
func SubCommit(a, b []byte) ([]byte, error) {
	pa, err := decodeCommit(a)
	if err != nil {
		return nil, err
	}
	pb, err := decodeCommit(b)
	if err != nil {
		return nil, err
	}
	return pa.add(pb.neg()).encodeAllowIdentity(), nil
}

// ProveRange returns a range proof that commit opens to a 64-bit value.
func ProveRange(o Opening) ([]byte, error) {
	commit, err := Commit(o)
	if err != nil {
		return nil, err
	}
	blinds := make([]*big.Int, rangeBits)
	bitCommits := make([]*point, rangeBits)
	var blindSum = big.NewInt(0)
	out := make([]byte, 0, rangeProofSize)
	for i := 0; i < rangeBits; i++ {
		bit := (o.Value >> uint(i)) & 1
		r, err := randomScalar()
		if err != nil {
			return nil, err
		}
		blinds[i] = r
		c := basePoint().scalarMult(r)
		if bit == 1 {
			c = c.add(pedersenH)
		}
		bitCommits[i] = c
		out = append(out, c.encodeAllowIdentity()...)
		// Weighted blinding of the bits must equal the commitment's blinding.
		blindSum = scalarAdd(blindSum, scalarMul(r, new(big.Int).Lsh(big.NewInt(1), uint(i))))
	}
	for i := 0; i < rangeBits; i++ {
		bit := (o.Value >> uint(i)) & 1
		proof, err := proveBit(bitCommits[i], blinds[i], bit)
		if err != nil {
			return nil, err
		}
		out = append(out, proof...)
	}
	// Linking: sum 2^i C_i - C = (blindSum - r) * G, prove knowledge of that excess
	// is unnecessary if we instead adjust the last bit blinding so the sum matches.
	// The prover regenerates... simpler: the linking proof shows the difference
	// is a multiple of G, i.e. the committed values match.
	_ = commit
	r, err := scalarCanonicalOrReduce(o.Blind)
	if err != nil {
		return nil, err
	}
	excess := scalarSub(blindSum, r)
	link, err := proveDLog(excess, mustCommit(commit), bitCommits)
	if err != nil {
		return nil, err
	}
	return append(out, link...), nil
}

func scalarCanonicalOrReduce(b []byte) (*big.Int, error) {
	if s, err := scalarCanonical(b); err == nil {
		return s, nil
	}
	if len(b) != 32 {
		return nil, errors.New("blinding must be 32 bytes")
	}
	return scalarFromLE(b), nil
}

func mustCommit(b []byte) *point {
	p, err := decodeCommit(b)
	if err != nil {
		panic(err)
	}
	return p
}

// VerifyRange checks a range proof for commit.
func VerifyRange(commit, proof []byte) error {
	if len(proof) != rangeProofSize {
		return fmt.Errorf("range proof is %d bytes, want %d", len(proof), rangeProofSize)
	}
	C, err := decodeCommit(commit)
	if err != nil {
		return err
	}
	bits := make([]*point, rangeBits)
	off := 0
	for i := 0; i < rangeBits; i++ {
		p, err := decodeCommit(proof[off : off+32])
		if err != nil {
			return fmt.Errorf("bit %d commitment: %w", i, err)
		}
		bits[i] = p
		off += 32
	}
	for i := 0; i < rangeBits; i++ {
		if err := verifyBit(bits[i], proof[off:off+160]); err != nil {
			return fmt.Errorf("bit %d: %w", i, err)
		}
		off += 160
	}
	return verifyDLog(C, bits, proof[off:])
}

// proveBit is a Schnorr OR proof that C is a commitment to 0 or to 1.
func proveBit(C *point, r *big.Int, bit uint64) ([]byte, error) {
	// Y0 = C (bit 0), Y1 = C - H (bit 1). Real branch knows discrete log to G.
	Y0 := C
	Y1 := C.add(pedersenH.neg())
	k, err := randomScalar()
	if err != nil {
		return nil, err
	}
	var eFake, sFake *big.Int
	eFake, err = randomScalar()
	if err != nil {
		return nil, err
	}
	sFake, err = randomScalar()
	if err != nil {
		return nil, err
	}
	var R0, R1 *point
	if bit == 0 {
		R0 = basePoint().scalarMult(k)
		// Fake branch 1: R1 = s1*G - e1*Y1
		R1 = basePoint().scalarMult(sFake).add(Y1.scalarMult(eFake).neg())
	} else {
		R1 = basePoint().scalarMult(k)
		R0 = basePoint().scalarMult(sFake).add(Y0.scalarMult(eFake).neg())
	}
	e := bitChallenge(C, R0, R1)
	var e0, e1, s0, s1 *big.Int
	if bit == 0 {
		e1 = eFake
		e0 = scalarSub(e, e1)
		s0 = scalarAdd(k, scalarMul(e0, r))
		s1 = sFake
	} else {
		e0 = eFake
		e1 = scalarSub(e, e0)
		s1 = scalarAdd(k, scalarMul(e1, r))
		s0 = sFake
	}
	out := make([]byte, 0, 160)
	out = append(out, R0.encodeAllowIdentity()...)
	out = append(out, R1.encodeAllowIdentity()...)
	out = append(out, scalarBytes(s0)...)
	out = append(out, scalarBytes(s1)...)
	out = append(out, scalarBytes(e0)...)
	return out, nil
}

func verifyBit(C *point, proof []byte) error {
	if len(proof) != 160 {
		return errors.New("bad bit proof length")
	}
	R0, err := decodeCommit(proof[0:32])
	if err != nil {
		return err
	}
	R1, err := decodeCommit(proof[32:64])
	if err != nil {
		return err
	}
	s0, err := scalarCanonical(proof[64:96])
	if err != nil {
		return err
	}
	s1, err := scalarCanonical(proof[96:128])
	if err != nil {
		return err
	}
	e0, err := scalarCanonical(proof[128:160])
	if err != nil {
		return err
	}
	e := bitChallenge(C, R0, R1)
	e1 := scalarSub(e, e0)
	Y0 := C
	Y1 := C.add(pedersenH.neg())
	// s*G == R + e*Y
	if !basePoint().scalarMult(s0).encodeAllowIdentityEqual(R0.add(Y0.scalarMult(e0))) {
		return errors.New("bit proof branch 0 failed")
	}
	if !basePoint().scalarMult(s1).encodeAllowIdentityEqual(R1.add(Y1.scalarMult(e1))) {
		return errors.New("bit proof branch 1 failed")
	}
	return nil
}

func (p *point) encodeAllowIdentityEqual(q *point) bool {
	return bytesEqual(p.encodeAllowIdentity(), q.encodeAllowIdentity())
}

func bitChallenge(C, R0, R1 *point) *big.Int {
	h := sha256.New()
	h.Write([]byte("dnas-range-bit"))
	h.Write(C.encodeAllowIdentity())
	h.Write(R0.encodeAllowIdentity())
	h.Write(R1.encodeAllowIdentity())
	return hashToScalar(h.Sum(nil))
}

// proveDLog shows sum(2^i C_i) - C is a multiple of G, so the bit values
// reconstruct the committed value. excess is the blinding difference.
func proveDLog(excess *big.Int, C *point, bits []*point) ([]byte, error) {
	P := identity()
	for i, b := range bits {
		P = P.add(b.scalarMult(new(big.Int).Lsh(big.NewInt(1), uint(i))))
	}
	P = P.add(C.neg())
	k, err := randomScalar()
	if err != nil {
		return nil, err
	}
	R := basePoint().scalarMult(k)
	e := linkChallenge(C, bits, R, P)
	s := scalarAdd(k, scalarMul(e, excess))
	return append(R.encodeAllowIdentity(), scalarBytes(s)...), nil
}

func verifyDLog(C *point, bits []*point, proof []byte) error {
	if len(proof) != 64 {
		return errors.New("bad linking proof")
	}
	R, err := decodeCommit(proof[:32])
	if err != nil {
		return err
	}
	s, err := scalarCanonical(proof[32:])
	if err != nil {
		return err
	}
	P := identity()
	for i, b := range bits {
		P = P.add(b.scalarMult(new(big.Int).Lsh(big.NewInt(1), uint(i))))
	}
	P = P.add(C.neg())
	e := linkChallenge(C, bits, R, P)
	if !basePoint().scalarMult(s).encodeAllowIdentityEqual(R.add(P.scalarMult(e))) {
		return errors.New("range proof does not match the commitment")
	}
	return nil
}

func linkChallenge(C *point, bits []*point, R, P *point) *big.Int {
	h := sha256.New()
	h.Write([]byte("dnas-range-link"))
	h.Write(C.encodeAllowIdentity())
	for _, b := range bits {
		h.Write(b.encodeAllowIdentity())
	}
	h.Write(R.encodeAllowIdentity())
	h.Write(P.encodeAllowIdentity())
	return hashToScalar(h.Sum(nil))
}

// ProveOpen shows that commit opens to value, without revealing the blinding.
// Used by shield and unshield, where the value is already public.
func ProveOpen(o Opening) ([]byte, error) {
	C, err := Commit(o)
	if err != nil {
		return nil, err
	}
	r, err := scalarCanonicalOrReduce(o.Blind)
	if err != nil {
		return nil, err
	}
	// C - v*H = r*G
	k, err := randomScalar()
	if err != nil {
		return nil, err
	}
	R := basePoint().scalarMult(k)
	e := openChallenge(C, o.Value, R.encodeAllowIdentity())
	s := scalarAdd(k, scalarMul(e, r))
	return append(R.encodeAllowIdentity(), scalarBytes(s)...), nil
}

// VerifyOpen checks an opening proof for a public value.
func VerifyOpen(commit []byte, value uint64, proof []byte) error {
	if len(proof) != 64 {
		return errors.New("opening proof must be 64 bytes")
	}
	C, err := decodeCommit(commit)
	if err != nil {
		return err
	}
	R, err := decodeCommit(proof[:32])
	if err != nil {
		return err
	}
	s, err := scalarCanonical(proof[32:])
	if err != nil {
		return err
	}
	P := C.add(pedersenH.scalarMult(new(big.Int).SetUint64(value)).neg())
	e := openChallenge(commit, value, proof[:32])
	if !basePoint().scalarMult(s).encodeAllowIdentityEqual(R.add(P.scalarMult(e))) {
		return errors.New("opening proof failed")
	}
	return nil
}

func openChallenge(commit []byte, value uint64, R []byte) *big.Int {
	var v [8]byte
	binary.BigEndian.PutUint64(v[:], value)
	h := sha256.New()
	h.Write([]byte("dnas-open"))
	h.Write(commit)
	h.Write(v[:])
	h.Write(R)
	return hashToScalar(h.Sum(nil))
}

// SealOpening encrypts an opening to a 32-byte key.
func SealOpening(key []byte, o Opening) ([]byte, error) {
	if len(key) != 32 {
		return nil, errors.New("opening key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	var plain [40]byte
	binary.BigEndian.PutUint64(plain[:8], o.Value)
	copy(plain[8:], o.Blind)
	return gcm.Seal(nonce, nonce, plain[:], nil), nil
}

// OpenSealed decrypts an opening.
func OpenSealed(key, blob []byte) (Opening, error) {
	if len(key) != 32 {
		return Opening{}, errors.New("opening key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return Opening{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return Opening{}, err
	}
	if len(blob) < gcm.NonceSize() {
		return Opening{}, errors.New("sealed opening is truncated")
	}
	nonce, ct := blob[:gcm.NonceSize()], blob[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return Opening{}, err
	}
	if len(plain) != 40 {
		return Opening{}, errors.New("sealed opening has the wrong length")
	}
	return Opening{Value: binary.BigEndian.Uint64(plain[:8]), Blind: append([]byte(nil), plain[8:]...)}, nil
}

// OpeningKey derives an AES key from a shared secret.
func OpeningKey(shared []byte) []byte {
	sum := sha256.Sum256(append([]byte("dnas-conf-enc"), shared...))
	return sum[:]
}
