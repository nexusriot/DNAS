package wallet

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"testing"
)

func TestFrostTwoOfThree(t *testing.T) {
	group, shares, err := FrostKeygen(2, 3)
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("threshold payment")
	sig, err := FrostSignLocal(group, shares[:2], msg)
	if err != nil {
		t.Fatal(err)
	}
	if !ed25519.Verify(ed25519.PublicKey(group.PublicKey), msg, sig) {
		t.Fatal("frost signature did not verify as ed25519")
	}
	sig2, err := FrostSignLocal(group, []FrostShare{shares[0], shares[2]}, msg)
	if err != nil {
		t.Fatal(err)
	}
	if !ed25519.Verify(ed25519.PublicKey(group.PublicKey), msg, sig2) {
		t.Fatal("the other quorum's signature did not verify")
	}
	if _, err := FrostSignLocal(group, shares[:1], msg); err == nil {
		t.Fatal("one share produced a signature")
	}
}

// RFC 9591 Appendix E.1. The vector fixes the nonces, so this checks the
// binding factors, the group commitment and the aggregate against the RFC
// rather than against ourselves.
func TestFrostRFC9591Vector(t *testing.T) {
	must := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	groupPub := must("15d21ccd7ee42959562fc8aa63224c8851fb3ec85a3faf66040d380fb9738673")
	msg := must("74657374")
	group := FrostGroup{Threshold: 2, PublicKey: groupPub, SharePubKeys: map[uint16][]byte{}}
	shares := map[uint16]FrostShare{
		1: {ID: 1, Secret: must("929dcc590407aae7d388761cddb0c0db6f5627aea8e217f4a033f2ec83d93509")},
		3: {ID: 3, Secret: must("d3cb090a075eb154e82fdb4b3cb507f110040905468bb9c46da8bdea643a9a02")},
	}
	nonces := map[uint16]FrostNonce{
		1: {Hiding: must("812d6104142944d5a55924de6d49940956206909f2acaeedecda2b726e630407"), Binding: must("b1110165fc2334149750b28dd813a39244f315cff14d4e89e6142f262ed83301")},
		3: {Hiding: must("c256de65476204095ebdc01bd11dc10e57b36bc96284595b8215222374f99c0e"), Binding: must("243d71944d929063bc51205714ae3c2218bd3451d0214dfb5aeec2a90c35180d")},
	}
	commits := []FrostCommit{
		{ID: 1, Hiding: must("b5aa8ab305882a6fc69cbee9327e5a45e54c08af61ae77cb8207be3d2ce13de3"), Binding: must("67e98ab55aa310c3120418e5050c9cf76cf387cb20ac9e4b6fdb6f82a469f932")},
		{ID: 3, Hiding: must("cfbdb165bd8aad6eb79deb8d287bcc0ab6658ae57fdcc98ed12c0669e90aec91"), Binding: must("7487bc41a6e712eea2f2af24681b58b1cf1da278ea11fe4e8b78398965f13552")},
	}
	// Binding factors from the vector.
	rho, err := bindingFactors(groupPub, sortCommits(commits), msg)
	if err != nil {
		t.Fatal(err)
	}
	if got := scalarBytes(rho[1]); !bytes.Equal(got, must("f2cb9d7dd9beff688da6fcc83fa89046b3479417f47f55600b106760eb3b5603")) {
		t.Fatalf("P1 binding factor %x", got)
	}
	if got := scalarBytes(rho[3]); !bytes.Equal(got, must("b087686bf35a13f3dc78e780a34b0fe8a77fef1b9938c563f5573d71d8d7890f")) {
		t.Fatalf("P3 binding factor %x", got)
	}
	sigShares := map[uint16][]byte{}
	for _, id := range []uint16{1, 3} {
		z, err := FrostSignRound(shares[id], group, nonces[id], msg, commits)
		if err != nil {
			t.Fatal(err)
		}
		sigShares[id] = z
	}
	if !bytes.Equal(sigShares[1], must("001719ab5a53ee1a12095cd088fd149702c0720ce5fd2f29dbecf24b7281b603")) {
		t.Fatalf("P1 share %x", sigShares[1])
	}
	if !bytes.Equal(sigShares[3], must("bd86125de990acc5e1f13781d8e32c03a9bbd4c53539bbc106058bfd14326007")) {
		t.Fatalf("P3 share %x", sigShares[3])
	}
	sig, err := FrostAggregate(group, msg, commits, sigShares)
	if err != nil {
		t.Fatal(err)
	}
	want := must("36282629c383bb820a88b71cae937d41f2f2adfcc3d02e55507e2fb9e2dd3cbebd9d2b0844e49ae0f3fa935161e1419aab7b47d21a37ebeae1f17d4987b3160b")
	if !bytes.Equal(sig, want) {
		t.Fatalf("signature %x want %x", sig, want)
	}
}
