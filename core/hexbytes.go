package core

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// HexBytes is a byte string that is hex TEXT on the JSON surface and raw bytes
// everywhere else.
//
// A transaction used to hold every key, signature, preimage and script as a hex
// string. That is the representation JSON wants and the worst one for
// everything else: a 32-byte key took 64 bytes of memory plus a string header,
// every signature check decoded two strings first, and every encoder had to
// guess per field whether a string was "really" hex. Holding the bytes makes
// the memory half the size, verification decode-free, and the binary codecs
// exact instead of heuristic.
//
// What it must NOT change is any consensus or API byte:
//
//   - JSON is unchanged. A HexBytes marshals as its lowercase hex string (an
//     empty one as ""), and unmarshals from a hex string of either case. The
//     HTTP API, the CLI's envelope files, the explorer, the TUI and the GUI all
//     keep reading and writing what they always did.
//   - The consensus encoding is unchanged. It hashes the hex TEXT of these
//     fields (see codec.go), so a txid, a fee-bearing size and a signing
//     preimage are exactly what they were; the codec writes the text form from
//     the bytes. Changing it would fork every existing chain.
//
// One consequence, stated rather than discovered: hex is case-insensitive and
// bytes are not, so a field that arrived as uppercase text now re-encodes as
// lowercase. A transaction whose txid was ever computed over uppercase hex
// would hash differently here. No tool in this repository emits uppercase, and
// a chain containing one would have been a malleability the old representation
// permitted; this one cannot.
type HexBytes []byte

// ParseHex decodes a hex string into a HexBytes. The empty string is nil.
func ParseHex(s string) (HexBytes, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := hex.DecodeString(s)
	if err != nil {
		return nil, err
	}
	return HexBytes(raw), nil
}

// MustHex is ParseHex for a literal known to be valid: a test fixture, a
// constant. It panics on bad input, which is a programming error there.
func MustHex(s string) HexBytes {
	h, err := ParseHex(s)
	if err != nil {
		panic(fmt.Sprintf("core.MustHex(%q): %v", s, err))
	}
	return h
}

// String is the lowercase hex text, which is also the consensus encoding's
// spelling of the field.
func (h HexBytes) String() string { return hex.EncodeToString(h) }

// IsEmpty reports whether the field is unset.
func (h HexBytes) IsEmpty() bool { return len(h) == 0 }

// Equal reports whether two fields hold the same bytes.
func (h HexBytes) Equal(o HexBytes) bool { return bytes.Equal(h, o) }

// Clone returns an independent copy, so a caller that mutates what it was
// handed cannot reach into a transaction another goroutine is reading.
func (h HexBytes) Clone() HexBytes {
	if h == nil {
		return nil
	}
	return append(HexBytes(nil), h...)
}

// MarshalJSON writes the lowercase hex string. A nil or empty value is "" and
// never null, which is what the string field it replaced produced.
func (h HexBytes) MarshalJSON() ([]byte, error) {
	out := make([]byte, 0, 2+2*len(h))
	out = append(out, '"')
	out = hex.AppendEncode(out, h)
	return append(out, '"'), nil
}

// UnmarshalJSON reads a hex string. null and "" both give an empty value.
func (h *HexBytes) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		*h = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return errors.New("expected a hex string")
	}
	v, err := ParseHex(s)
	if err != nil {
		return fmt.Errorf("not valid hex: %w", err)
	}
	*h = v
	return nil
}

// hexList renders a list of fields as their hex text.
func hexList(hs []HexBytes) []string {
	if len(hs) == 0 {
		return nil
	}
	out := make([]string, len(hs))
	for i, h := range hs {
		out[i] = h.String()
	}
	return out
}

// parseHexList is hexList's inverse.
func parseHexList(ss []string) ([]HexBytes, error) {
	if len(ss) == 0 {
		return nil, nil
	}
	out := make([]HexBytes, len(ss))
	for i, s := range ss {
		h, err := ParseHex(s)
		if err != nil {
			return nil, fmt.Errorf("item %d: %w", i, err)
		}
		out[i] = h
	}
	return out, nil
}

// hexListRaw views a list of fields as plain byte slices, for APIs that take
// [][]byte.
func hexListRaw(hs []HexBytes) [][]byte {
	out := make([][]byte, len(hs))
	for i, h := range hs {
		out[i] = h
	}
	return out
}
