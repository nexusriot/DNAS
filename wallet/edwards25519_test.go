package wallet

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"testing"
)

func TestEdwardsBaseMatchesStdlib(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	scalar, _ := clampedSecret(priv.Seed())
	got := basePoint().scalarMult(scalar).encode()
	if !bytes.Equal(got, pub) {
		t.Fatalf("derived public key %x, stdlib %x", got, pub)
	}
	p, err := decodePoint(pub)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(p.encode(), pub) {
		t.Fatal("round-trip encoding changed the public key")
	}
}

func TestSignScalarVerifiesWithStdlib(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	scalar, prefix := clampedSecret(priv.Seed())
	msg := []byte("frost-and-stealth")
	sig := SignScalar(scalar, pub, msg, prefix)
	if !ed25519.Verify(pub, msg, sig) {
		t.Fatal("scalar signature did not verify")
	}
	std := ed25519.Sign(priv, msg)
	if !bytes.Equal(sig, std) {
		t.Fatal("scalar signature with the seed prefix should match crypto/ed25519")
	}
}

func TestDecodeRejectsIdentity(t *testing.T) {
	id := identity().encode()
	if _, err := decodePoint(id); err == nil {
		t.Fatal("identity decoded")
	}
}
