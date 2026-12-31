package wallet

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
)

// Stealth addresses.
//
// A recipient publishes a meta-address: an X25519 scan key and an Ed25519
// spend key. The payer draws an ephemeral X25519 key, hashes the shared
// secret into a tweak, and pays a one-time address spendPub + tweak*G.
// Only the holder of the scan key can recognise the payment, and only the
// holder of the spend key can spend it. The chain sees an ordinary address.

const stealthMetaPrefix = "dnass"

// StealthMeta is a published stealth meta-address.
type StealthMeta struct {
	Scan  []byte // 32-byte X25519 public key
	Spend []byte // 32-byte Ed25519 public key
}

// StealthKeys is the private half of a meta-address.
type StealthKeys struct {
	Scan  *ecdh.PrivateKey
	Spend *Wallet
}

// NewStealthKeys generates a scan key and a spend key.
func NewStealthKeys() (*StealthKeys, error) {
	scan, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	spend, err := New()
	if err != nil {
		return nil, err
	}
	return &StealthKeys{Scan: scan, Spend: spend}, nil
}

// Meta returns the publishable meta-address.
func (k *StealthKeys) Meta() StealthMeta {
	return StealthMeta{Scan: k.Scan.PublicKey().Bytes(), Spend: k.Spend.PublicKey()}
}

// EncodeMeta renders a meta-address as dnass || hex(scan||spend).
func EncodeMeta(m StealthMeta) string {
	return stealthMetaPrefix + hex.EncodeToString(append(append([]byte{}, m.Scan...), m.Spend...))
}

// ParseMeta decodes EncodeMeta's output.
func ParseMeta(s string) (StealthMeta, error) {
	if len(s) != len(stealthMetaPrefix)+128 || s[:len(stealthMetaPrefix)] != stealthMetaPrefix {
		return StealthMeta{}, errors.New("stealth meta-address must be dnass followed by 128 hex digits")
	}
	raw, err := hex.DecodeString(s[len(stealthMetaPrefix):])
	if err != nil {
		return StealthMeta{}, err
	}
	return StealthMeta{Scan: raw[:32], Spend: raw[32:]}, nil
}

func stealthTweak(shared []byte) *big.Int {
	sum := sha512.Sum512(append([]byte("dnas-stealth"), shared...))
	return scalarFromLE(sum[:])
}

// PayStealth returns a one-time address and the ephemeral public key to put
// on the transaction.
func PayStealth(m StealthMeta) (addr string, ephemeral []byte, shared []byte, err error) {
	scanPub, err := ecdh.X25519().NewPublicKey(m.Scan)
	if err != nil {
		return "", nil, nil, fmt.Errorf("scan key: %w", err)
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, nil, err
	}
	shared, err = eph.ECDH(scanPub)
	if err != nil {
		return "", nil, nil, err
	}
	spend, err := decodePoint(m.Spend)
	if err != nil {
		return "", nil, nil, fmt.Errorf("spend key: %w", err)
	}
	one := spend.add(basePoint().scalarMult(stealthTweak(shared)))
	return AddressFromPubKey(ed25519.PublicKey(one.encode())), eph.PublicKey().Bytes(), shared, nil
}

// ScanStealth reports whether ephemeral paid this meta-address at addr, and
// if so returns the one-time secret scalar and public key.
func (k *StealthKeys) ScanStealth(ephemeral []byte, addr string) (scalar *big.Int, pub []byte, shared []byte, ok bool) {
	eph, err := ecdh.X25519().NewPublicKey(ephemeral)
	if err != nil {
		return nil, nil, nil, false
	}
	shared, err = k.Scan.ECDH(eph)
	if err != nil {
		return nil, nil, nil, false
	}
	spendScalar, _ := clampedSecret(k.Spend.priv.Seed())
	tweak := stealthTweak(shared)
	scalar = scalarAdd(spendScalar, tweak)
	pub = basePoint().scalarMult(scalar).encode()
	if AddressFromPubKey(ed25519.PublicKey(pub)) != addr {
		return nil, nil, nil, false
	}
	return scalar, pub, shared, true
}

// X25519FromSeed derives the X25519 private key that matches an Ed25519 seed,
// so a confidential payment can be encrypted to a normal wallet.
func X25519FromSeed(seed []byte) (*ecdh.PrivateKey, error) {
	scalar, _ := clampedSecret(seed)
	return ecdh.X25519().NewPrivateKey(scalarBytes(scalar))
}

// X25519FromEd25519Pub maps an Ed25519 public key to the matching X25519 key.
func X25519FromEd25519Pub(pub []byte) ([]byte, error) {
	p, err := decodePoint(pub)
	if err != nil {
		return nil, err
	}
	_, y := p.affine()
	// u = (1+y)/(1-y)
	num := feAdd(big.NewInt(1), y)
	den := feSub(big.NewInt(1), y)
	if den.Sign() == 0 {
		return nil, errors.New("ed25519 public key has no montgomery form")
	}
	u := feMul(num, feInv(den))
	be := u.FillBytes(make([]byte, 32))
	return reverseCopy(be), nil
}

// WalletX25519 is the X25519 key of a normal wallet, for decrypting a
// confidential opening sent to its address.
func (w *Wallet) WalletX25519() (*ecdh.PrivateKey, error) {
	return X25519FromSeed(w.priv.Seed())
}
