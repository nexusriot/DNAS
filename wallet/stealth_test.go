package wallet

import "testing"

func TestStealthPayAndScan(t *testing.T) {
	keys, err := NewStealthKeys()
	if err != nil {
		t.Fatal(err)
	}
	meta := keys.Meta()
	parsed, err := ParseMeta(EncodeMeta(meta))
	if err != nil {
		t.Fatal(err)
	}
	addr, eph, shared, err := PayStealth(parsed)
	if err != nil {
		t.Fatal(err)
	}
	scalar, pub, gotShared, ok := keys.ScanStealth(eph, addr)
	if !ok {
		t.Fatal("recipient did not recognise the payment")
	}
	if AddressFromPubKey(pub) != addr {
		t.Fatal("one-time public key does not match the address")
	}
	if !bytesEqual(shared, gotShared) {
		t.Fatal("shared secrets differ")
	}
	msg := []byte("spend the one-time output")
	sig := SignScalar(scalar, pub, msg, nil)
	if !VerifyRaw(pub, sig, msg) {
		t.Fatal("one-time signature did not verify")
	}
	other, _ := NewStealthKeys()
	if _, _, _, ok := other.ScanStealth(eph, addr); ok {
		t.Fatal("a different meta-address recognised the payment")
	}
}
