package wallet

import "testing"

func TestRangeProofRoundTrip(t *testing.T) {
	for _, v := range []uint64{0, 1, 2, 255, 1 << 32, ^uint64(0)} {
		blind, err := NewBlind()
		if err != nil {
			t.Fatal(err)
		}
		o := Opening{Value: v, Blind: blind}
		c, err := Commit(o)
		if err != nil {
			t.Fatal(err)
		}
		proof, err := ProveRange(o)
		if err != nil {
			t.Fatalf("prove %d: %v", v, err)
		}
		if err := VerifyRange(c, proof); err != nil {
			t.Fatalf("verify %d: %v", v, err)
		}
		open, err := ProveOpen(o)
		if err != nil {
			t.Fatal(err)
		}
		if err := VerifyOpen(c, v, open); err != nil {
			t.Fatalf("open %d: %v", v, err)
		}
		if err := VerifyOpen(c, v+1, open); err == nil {
			t.Fatalf("opening proof for %d accepted value %d", v, v+1)
		}
	}
}

func TestRangeProofRejectsTampering(t *testing.T) {
	blind, _ := NewBlind()
	o := Opening{Value: 7, Blind: blind}
	c, _ := Commit(o)
	proof, err := ProveRange(o)
	if err != nil {
		t.Fatal(err)
	}
	proof[0] ^= 1
	if err := VerifyRange(c, proof); err == nil {
		t.Fatal("tampered range proof accepted")
	}
}

func TestCommitHomomorphic(t *testing.T) {
	b1, _ := NewBlind()
	b2, _ := NewBlind()
	c1, _ := Commit(Opening{Value: 5, Blind: b1})
	c2, _ := Commit(Opening{Value: 9, Blind: b2})
	sum, err := AddCommit(c1, c2)
	if err != nil {
		t.Fatal(err)
	}
	// 5+9 with blinding b1+b2
	s1, _ := scalarCanonical(b1)
	s2, _ := scalarCanonical(b2)
	want, _ := Commit(Opening{Value: 14, Blind: scalarBytes(scalarAdd(s1, s2))})
	if !bytesEqual(sum, want) {
		t.Fatal("commitments do not add")
	}
}

func TestSealOpening(t *testing.T) {
	blind, _ := NewBlind()
	o := Opening{Value: 42, Blind: blind}
	key := OpeningKey([]byte("shared"))
	blob, err := SealOpening(key, o)
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenSealed(key, blob)
	if err != nil {
		t.Fatal(err)
	}
	if got.Value != 42 || !bytesEqual(got.Blind, blind) {
		t.Fatalf("opened %+v", got)
	}
}
