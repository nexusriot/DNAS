package core

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

func mustHexList(ss []string) []HexBytes {
	out := make([]HexBytes, len(ss))
	for i, s := range ss {
		out[i] = MustHex(s)
	}
	return out
}

// The tests below pin HexBytes' JSON surface, which is part of the HTTP API and
// the CLI envelope format and must not move with the in-memory representation.

func TestHexBytesJSONRoundTrip(t *testing.T) {
	// Marshal: lowercase text; empty and nil are "" and never null.
	for _, tc := range []struct {
		in   HexBytes
		want string
	}{
		{nil, `""`},
		{HexBytes{}, `""`},
		{HexBytes{0xde, 0xad, 0xBE, 0xef}, `"deadbeef"`},
	} {
		got, err := json.Marshal(tc.in)
		if err != nil || string(got) != tc.want {
			t.Errorf("Marshal(%x) = %s, %v; want %s", []byte(tc.in), got, err, tc.want)
		}
	}

	// Unmarshal: "" is nil, either case decodes to the same bytes.
	var h HexBytes
	if err := json.Unmarshal([]byte(`""`), &h); err != nil || h != nil {
		t.Errorf(`"" -> %#v, %v; want nil`, h, err)
	}
	h = HexBytes{1}
	if err := json.Unmarshal([]byte(`null`), &h); err != nil || h != nil {
		t.Errorf("null -> %#v, %v; want nil, no error", h, err)
	}
	var lo, up HexBytes
	if err := json.Unmarshal([]byte(`"deadbeef"`), &lo); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`"DEADBEEF"`), &up); err != nil {
		t.Fatalf("uppercase refused: %v", err)
	}
	if !lo.Equal(up) || !lo.Equal(HexBytes{0xde, 0xad, 0xbe, 0xef}) {
		t.Errorf("case changed the decoded bytes: %x vs %x", []byte(lo), []byte(up))
	}
	norm, _ := json.Marshal(up)
	if string(norm) != `"deadbeef"` {
		t.Errorf("uppercase input re-marshalled as %s, want lowercase", norm)
	}

	for _, bad := range []string{`"abc"`, `"zz"`, `"0x00"`, `"de ad"`, `123`, `true`, `{}`, `["aa"]`} {
		var x HexBytes
		if err := json.Unmarshal([]byte(bad), &x); err == nil {
			t.Errorf("Unmarshal(%s) accepted, got %x", bad, []byte(x))
		}
	}
}

func TestHexBytesOmitEmpty(t *testing.T) {
	type s struct {
		A HexBytes `json:"a,omitempty"`
		B HexBytes `json:"b,omitempty"`
		C HexBytes `json:"c"`
	}
	out, err := json.Marshal(s{A: HexBytes{}, B: HexBytes{0xab}})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `{"b":"ab","c":""}` {
		t.Fatalf("got %s", out)
	}
}

func TestParseHexAndStringHelpers(t *testing.T) {
	if h, err := ParseHex(""); h != nil || err != nil {
		t.Errorf(`ParseHex("") = %v, %v`, h, err)
	}
	if _, err := ParseHex("abc"); err == nil {
		t.Error("odd-length hex accepted")
	}
	if got := MustHex("ABcd").String(); got != "abcd" {
		t.Errorf("String() = %q, want lowercase", got)
	}
	c := MustHex("0102")
	d := c.Clone()
	d[0] = 9
	if c[0] != 1 {
		t.Error("Clone shares memory")
	}
	if HexBytes(nil).Clone() != nil {
		t.Error("Clone of nil should be nil")
	}
}

// Transaction JSON must be exactly what the hex-string version produced.
func TestTransactionJSONMatchesHexStringForm(t *testing.T) {
	w, _ := wallet.New()
	bob, _ := wallet.New()
	tx := signedTx(t, w, bob.Address(), Coin, 1000, 7)
	want := map[string]any{
		"from": tx.From, "to": tx.To, "amount": float64(Coin), "fee": float64(1000), "nonce": float64(7),
		"pubkey":    w.PublicKeyHex(),
		"signature": hexOf(tx.Signature),
	}
	assertJSONEqual(t, tx, want)
	if want["signature"] == "" || want["signature"] != strings.ToLower(want["signature"].(string)) {
		t.Fatal("precondition: expected a non-empty lowercase signature")
	}

	// Every converted field populated at once.
	full := Transaction{
		From: "dnasa", To: "dnasb", Amount: 1, Fee: 2, Nonce: 3,
		PubKey: MustHex("0a0b"), Signature: MustHex("0c0d"),
		Multisig:   &MultisigScript{Threshold: 2, PubKeys: []HexBytes{MustHex("01"), MustHex("02")}},
		Signatures: []HexBytes{MustHex("aa"), MustHex("bb")},
		Script:     &ScriptAuth{Script: MustHex("51"), Args: []HexBytes{MustHex("ff"), MustHex("0102")}},
		HTLC:       &HTLCScript{Hash: MustHex("1234"), Recipient: MustHex("56"), Sender: MustHex("78"), Timeout: 9},
		Preimage:   MustHex("cafe"),
		Vault:      &VaultScript{Hot: MustHex("ab"), Cold: MustHex("cd"), Unlock: 5},
		FeePayer:   "dnasc", FeePayerPubKey: MustHex("ef01"), FeePayerSig: MustHex("2345"),
		Issue: &AssetIssue{Ticker: "ART", Supply: 1, Metadata: MustHex("ab12")},
	}
	wantFull := map[string]any{
		"from": "dnasa", "to": "dnasb", "amount": float64(1), "fee": float64(2), "nonce": float64(3),
		"pubkey": "0a0b", "signature": "0c0d",
		"multisig":   map[string]any{"threshold": float64(2), "pubkeys": []any{"01", "02"}},
		"signatures": []any{"aa", "bb"},
		"script":     map[string]any{"script": "51", "args": []any{"ff", "0102"}},
		"htlc":       map[string]any{"hash": "1234", "recipient": "56", "sender": "78", "timeout": float64(9)},
		"preimage":   "cafe",
		"vault":      map[string]any{"hot": "ab", "cold": "cd", "unlock": float64(5)},
		"fee_payer":  "dnasc", "fee_payer_pubkey": "ef01", "fee_payer_sig": "2345",
		"issue": map[string]any{"ticker": "ART", "supply": float64(1), "metadata": "ab12"},
	}
	assertJSONEqual(t, full, wantFull)

	// And it round-trips back to the same bytes.
	raw, _ := json.Marshal(full)
	var back Transaction
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Hash() != full.Hash() {
		t.Fatal("JSON round trip changed the txid")
	}
}

func hexOf(h HexBytes) string { return h.String() }

func assertJSONEqual(t *testing.T, v any, want map[string]any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("JSON differs from the hex-string form\n got %s\nwant %v", raw, want)
	}
}
