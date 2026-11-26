package core

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

// The block store's record format.
//
// Records used to be the block's JSON. That is portable and readable and also
// the most expensive representation available: every hash, public key and
// signature is stored as hex TEXT, so a 32-byte key occupies 64 bytes and a
// 64-byte signature occupies 128. On a chain of real payments the signatures
// alone are most of the file.
//
// This is a compact binary encoding instead. It is explicitly NOT the consensus
// codec: records are never hashed, so the format may change whenever it is
// worth changing. They are, however, also the P2P block encoding (wirecodec.go
// exports them), and the record version travels with the bytes, so a new
// version must stay decodable by the peers that will receive it. The other
// hard requirement is that an older file still loads, which the leading tag
// byte provides — a JSON record begins with '{', so the two are distinguishable
// without guessing.
//
// Hex fields are decoded to raw bytes where they are known to be hex of a fixed
// shape, and stored as length-prefixed text otherwise. Getting that wrong would
// silently corrupt a store, so every field round-trips through a test that
// compares the decoded block's HASH, not just its fields.

const storeRecordV2 byte = 0x02

// storeRecordV3 is V2 plus the header's Version field, which arrived with BIP9
// signaling (see versionbits.go). A V2 record predates the field and decodes with
// Version 0, which is what those blocks were mined with, so an existing store
// replays to the same hashes it always did.
const storeRecordV3 byte = 0x03

// storeRecordV4 is V3 plus a transaction's asset management operation (mint or
// burn). Records are versioned rather than extended in place because the
// transaction encoding is shared by every version: a V3 reader handed a V4
// record would read the operation's bytes as the next field.
const storeRecordV4 byte = 0x04

// storeRecordV5 is V4 plus the two scheduled header commitments, FilterRoot and
// HistoryRoot. They are part of the proof-of-work preimage once their upgrades
// activate, so a record that loses them replays to a different hash — which is
// why this is a new version rather than an optional tail on V4.
const storeRecordV5 byte = 0x05

// storeRecordV6 is V5 plus the three transaction fields V5 never carried: a
// script authorization (Transaction.Script), a name-service operation
// (Transaction.Name) and an NFT issuance's metadata commitment
// (AssetIssue.Metadata). All three are inside the transaction's hash, so a V5
// record of a transaction using them decoded to a DIFFERENT transaction — and,
// because this codec is also the peer wire format, every node receiving such a
// block over a binary connection saw a merkle-root mismatch and refused it.
//
// A record is written as V6 only when it holds one of those fields (see
// recordVersionFor). Every other block keeps its V5 bytes, so a store or peer
// that never sees the new features is byte-for-byte unchanged.
const storeRecordV6 byte = 0x06

// recordVersionFor is the oldest record version that carries every field of
// these transactions.
func recordVersionFor(txs []Transaction) byte {
	for _, t := range txs {
		if t.Script != nil || t.Name != nil || (t.Issue != nil && len(t.Issue.Metadata) > 0) {
			return storeRecordV6
		}
	}
	return storeRecordV5
}

// hexish marks a string that is expected to be lowercase hex. Storing it as raw
// bytes halves it; anything that does not decode is kept verbatim so a
// hand-edited or unusual value is never lost.
const (
	fieldText byte = 0 // stored as-is
	fieldHex  byte = 1 // stored as decoded bytes
)

// sbuf is an append-only buffer for store records.
type sbuf struct{ b []byte }

func (s *sbuf) byte(v byte) { s.b = append(s.b, v) }

func (s *sbuf) u64(v uint64) {
	var x [8]byte
	binary.BigEndian.PutUint64(x[:], v)
	s.b = append(s.b, x[:]...)
}

func (s *sbuf) u32(v uint32) {
	var x [4]byte
	binary.BigEndian.PutUint32(x[:], v)
	s.b = append(s.b, x[:]...)
}

func (s *sbuf) i64(v int64) { s.u64(uint64(v)) }

// str writes a length-prefixed string, storing it as raw bytes when it is hex.
func (s *sbuf) str(v string) {
	if raw, ok := decodeHexLower(v); ok {
		s.byte(fieldHex)
		s.u32(uint32(len(raw)))
		s.b = append(s.b, raw...)
		return
	}
	s.byte(fieldText)
	s.u32(uint32(len(v)))
	s.b = append(s.b, v...)
}

// hexb writes a byte field. A non-empty one is stored as raw bytes (fieldHex)
// and an empty one as zero-length text, which are exactly the bytes the string
// form wrote for the same value — so a record is identical to what an earlier
// build produced, and an older peer reads it unchanged.
func (s *sbuf) hexb(v HexBytes) {
	if len(v) == 0 {
		s.byte(fieldText)
		s.u32(0)
		return
	}
	s.byte(fieldHex)
	s.u32(uint32(len(v)))
	s.b = append(s.b, v...)
}

func (s *sbuf) hexbs(vs []HexBytes) {
	s.u32(uint32(len(vs)))
	for _, v := range vs {
		s.hexb(v)
	}
}

func (s *sbuf) strs(vs []string) {
	s.u32(uint32(len(vs)))
	for _, v := range vs {
		s.str(v)
	}
}

// optional writes a presence flag.
func (s *sbuf) optional(present bool) { s.byte(boolByte(present)) }

func boolByte(b bool) byte {
	if b {
		return 1
	}
	return 0
}

// srdr reads a store record.
type srdr struct {
	b   []byte
	i   int
	err error
}

func (r *srdr) fail(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf(format, args...)
	}
}

func (r *srdr) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || r.i+n > len(r.b) {
		r.fail("store record truncated: wanted %d bytes at offset %d of %d", n, r.i, len(r.b))
		return nil
	}
	out := r.b[r.i : r.i+n]
	r.i += n
	return out
}

func (r *srdr) byte() byte {
	b := r.take(1)
	if b == nil {
		return 0
	}
	return b[0]
}

func (r *srdr) u64() uint64 {
	b := r.take(8)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

func (r *srdr) u32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}

func (r *srdr) i64() int64 { return int64(r.u64()) }

func (r *srdr) str() string {
	kind := r.byte()
	n := int(r.u32())
	// A record field is bounded by the record itself, which openStore already
	// caps; this guards against a corrupt length before the allocation.
	if n > maxStoredBlockBytes {
		r.fail("store record field claims %d bytes", n)
		return ""
	}
	raw := r.take(n)
	if raw == nil {
		return ""
	}
	switch kind {
	case fieldHex:
		return encodeHexLower(raw)
	case fieldText:
		return string(raw)
	default:
		r.fail("unknown store field kind %#x", kind)
		return ""
	}
}

// hexb reads a byte field. The bytes are COPIED out of the record: a field that
// aliased its record would keep the whole buffer alive for as long as one key
// was, which is exactly the memory a byte representation is meant to save.
//
// An older record stored a non-hex or uppercase value as text; it is decoded
// here if it is hex at all, and refused if it is not, since a transaction with
// a malformed key was never valid.
func (r *srdr) hexb() HexBytes {
	kind := r.byte()
	n := int(r.u32())
	if n > maxStoredBlockBytes {
		r.fail("store record field claims %d bytes", n)
		return nil
	}
	raw := r.take(n)
	if raw == nil || n == 0 {
		return nil
	}
	switch kind {
	case fieldHex:
		return append(HexBytes(nil), raw...)
	case fieldText:
		dec, err := hex.DecodeString(string(raw))
		if err != nil {
			r.fail("store record holds a non-hex value in a byte field: %v", err)
			return nil
		}
		return HexBytes(dec)
	default:
		r.fail("unknown store field kind %#x", kind)
		return nil
	}
}

func (r *srdr) hexbs() []HexBytes {
	n := int(r.u32())
	if n > MaxBlockTxs*MaxMultisigKeysGuess {
		r.fail("store record string list claims %d entries", n)
		return nil
	}
	if n == 0 {
		return nil
	}
	out := make([]HexBytes, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, r.hexb())
		if r.err != nil {
			return nil
		}
	}
	return out
}

func (r *srdr) strs() []string {
	n := int(r.u32())
	if n > MaxBlockTxs*MaxMultisigKeysGuess {
		r.fail("store record string list claims %d entries", n)
		return nil
	}
	if n == 0 {
		return nil
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, r.str())
		if r.err != nil {
			return nil
		}
	}
	return out
}

// MaxMultisigKeysGuess bounds a decoded string list. It is deliberately loose:
// this is corruption defence for a local file, not a consensus rule, and the
// authoritative limits are checked when the block is validated.
const MaxMultisigKeysGuess = 64

func (r *srdr) optional() bool { return r.byte() == 1 }

// ---------------------------------------------------------------------------

// encodeBlockV2 writes a block in the pre-Version format. Nothing in the node
// writes V2 any more — encodeStoredBlock emits the newest version — but the
// decoder must keep reading it, and a compatibility test needs a way to produce
// one.
func encodeBlockV2(b Block) []byte {
	s := &sbuf{}
	s.byte(storeRecordV2)
	encodeBlockBody(s, b, storeRecordV2)
	return s.b
}

// encodeBlockV3 writes a block in the pre-AssetOp format, for the compatibility
// tests. Nothing writes V3 any more.
func encodeBlockV3(b Block) []byte {
	s := &sbuf{}
	s.byte(storeRecordV3)
	s.u32(b.Version)
	encodeBlockBody(s, b, storeRecordV3)
	return s.b
}

// encodeBlockV4 writes a block in the pre-commitment format, for the
// compatibility tests. Nothing writes V4 any more.
func encodeBlockV4(b Block) []byte {
	s := &sbuf{}
	s.byte(storeRecordV4)
	s.u32(b.Version)
	encodeBlockBody(s, b, storeRecordV4)
	return s.b
}

// encodeBlockV5 writes a block in the V5 compact store format. It cannot carry
// script, name or NFT-metadata fields; encodeBlockCurrent picks V6 for those.
func encodeBlockV5(b Block) []byte { return encodeBlockAt(b, storeRecordV5) }

// encodeBlockCurrent writes a block in the oldest record version that holds
// all of it (see recordVersionFor). This is what the store and the wire use.
func encodeBlockCurrent(b Block) []byte { return encodeBlockAt(b, recordVersionFor(b.Transactions)) }

func encodeBlockAt(b Block, version byte) []byte {
	s := &sbuf{}
	s.byte(version)
	s.u32(b.Version)
	encodeBlockBody(s, b, version)
	return s.b
}

// encodeBlockBody writes everything a record holds except its tag and Version,
// which is the part V2 and V3 share.
func encodeBlockBody(s *sbuf, b Block, version byte) {
	s.u64(b.Index)
	s.i64(b.Timestamp)
	s.str(b.PrevHash)
	s.str(b.MerkleRoot)
	s.str(b.StateRoot)
	s.u64(b.BaseFee)
	s.u32(b.Bits)
	s.u64(b.Nonce)
	s.str(b.Hash)
	if version >= storeRecordV5 {
		s.str(b.FilterRoot)
		s.str(b.HistoryRoot)
	}
	s.u32(uint32(len(b.Transactions)))
	for _, tx := range b.Transactions {
		encodeTxV2(s, tx, version)
	}
}

func encodeTxV2(s *sbuf, t Transaction, version byte) {
	s.str(t.From)
	s.str(t.To)
	s.u64(t.Amount)
	s.u64(t.Fee)
	s.u64(t.Nonce)
	s.u64(t.Expiry)
	s.u64(t.LockUntil)
	s.str(t.Memo)

	s.u32(uint32(len(t.Outputs)))
	for _, o := range t.Outputs {
		s.str(o.To)
		s.u64(o.Amount)
	}

	s.str(t.AssetID)
	s.optional(t.Issue != nil)
	if t.Issue != nil {
		s.str(t.Issue.Ticker)
		s.u64(t.Issue.Supply)
		if version >= storeRecordV6 {
			s.hexb(t.Issue.Metadata)
		}
	}
	if version >= storeRecordV4 {
		s.optional(t.AssetOp != nil)
		if t.AssetOp != nil {
			s.str(t.AssetOp.Op)
			s.u64(t.AssetOp.Amount)
			s.str(t.AssetOp.Ticker)
			s.u64(t.AssetOp.IssueNonce)
		}
	}

	s.hexb(t.PubKey)
	s.hexb(t.Signature)

	s.optional(t.Multisig != nil)
	if t.Multisig != nil {
		s.u32(uint32(t.Multisig.Threshold))
		s.hexbs(t.Multisig.PubKeys)
	}
	s.hexbs(t.Signatures)

	s.optional(t.HTLC != nil)
	if t.HTLC != nil {
		s.hexb(t.HTLC.Hash)
		s.hexb(t.HTLC.Recipient)
		s.hexb(t.HTLC.Sender)
		s.u64(t.HTLC.Timeout)
	}
	s.hexb(t.Preimage)

	s.optional(t.Vault != nil)
	if t.Vault != nil {
		s.hexb(t.Vault.Hot)
		s.hexb(t.Vault.Cold)
		s.u64(t.Vault.Unlock)
	}

	s.str(t.FeePayer)
	s.hexb(t.FeePayerPubKey)
	s.hexb(t.FeePayerSig)

	if version >= storeRecordV6 {
		s.optional(t.Script != nil)
		if t.Script != nil {
			s.hexb(t.Script.Script)
			s.hexbs(t.Script.Args)
		}
		s.optional(t.Name != nil)
		if t.Name != nil {
			s.str(t.Name.Op)
			s.str(t.Name.Name)
			s.str(t.Name.Target)
			s.u32(t.Name.Periods)
		}
	}
}

// decodeBlockV2 parses a pre-Version compact store record.
func decodeBlockV2(data []byte) (Block, error) {
	r := &srdr{b: data}
	if tag := r.byte(); tag != storeRecordV2 {
		return Block{}, fmt.Errorf("not a v2 store record (tag %#x)", tag)
	}
	return decodeBlockBody(r, storeRecordV2)
}

// decodeBlockV3 parses the current compact store record.
func decodeBlockV3(data []byte) (Block, error) {
	r := &srdr{b: data}
	if tag := r.byte(); tag != storeRecordV3 {
		return Block{}, fmt.Errorf("not a v3 store record (tag %#x)", tag)
	}
	version := r.u32()
	b, err := decodeBlockBody(r, storeRecordV3)
	b.Version = version
	return b, err
}

// decodeBlockV4 parses a pre-commitment compact store record.
func decodeBlockV4(data []byte) (Block, error) {
	r := &srdr{b: data}
	if tag := r.byte(); tag != storeRecordV4 {
		return Block{}, fmt.Errorf("not a v4 store record (tag %#x)", tag)
	}
	version := r.u32()
	b, err := decodeBlockBody(r, storeRecordV4)
	b.Version = version
	return b, err
}

// decodeBlockV5 parses a V5 compact store record.
func decodeBlockV5(data []byte) (Block, error) { return decodeBlockAt(data, storeRecordV5) }

// decodeBlockV6 parses the current compact store record.
func decodeBlockV6(data []byte) (Block, error) { return decodeBlockAt(data, storeRecordV6) }

func decodeBlockAt(data []byte, want byte) (Block, error) {
	r := &srdr{b: data}
	if tag := r.byte(); tag != want {
		return Block{}, fmt.Errorf("not a v%d store record (tag %#x)", want, tag)
	}
	version := r.u32()
	b, err := decodeBlockBody(r, want)
	b.Version = version
	return b, err
}

func decodeBlockBody(r *srdr, version byte) (Block, error) {
	var b Block
	b.Index = r.u64()
	b.Timestamp = r.i64()
	b.PrevHash = r.str()
	b.MerkleRoot = r.str()
	b.StateRoot = r.str()
	b.BaseFee = r.u64()
	b.Bits = r.u32()
	b.Nonce = r.u64()
	b.Hash = r.str()
	if version >= storeRecordV5 {
		b.FilterRoot = r.str()
		b.HistoryRoot = r.str()
	}

	n := int(r.u32())
	if r.err != nil {
		return Block{}, r.err
	}
	// A block may legitimately hold MaxBlockTxs plus its coinbase; anything far
	// past that is a corrupt length rather than a block.
	if n > MaxBlockTxs+1 {
		return Block{}, fmt.Errorf("store record claims %d transactions", n)
	}
	if n > 0 {
		b.Transactions = make([]Transaction, 0, n)
		for i := 0; i < n; i++ {
			tx := decodeTxV2(r, version)
			if r.err != nil {
				return Block{}, fmt.Errorf("transaction %d: %w", i, r.err)
			}
			b.Transactions = append(b.Transactions, tx)
		}
	}
	if r.err != nil {
		return Block{}, r.err
	}
	if r.i != len(r.b) {
		return Block{}, fmt.Errorf("store record has %d trailing bytes", len(r.b)-r.i)
	}
	return b, nil
}

func decodeTxV2(r *srdr, version byte) Transaction {
	var t Transaction
	t.From = r.str()
	t.To = r.str()
	t.Amount = r.u64()
	t.Fee = r.u64()
	t.Nonce = r.u64()
	t.Expiry = r.u64()
	t.LockUntil = r.u64()
	t.Memo = r.str()

	if n := int(r.u32()); n > 0 {
		if n > MaxTxOutputs*2 { // loose corruption guard; consensus checks the real cap
			r.fail("transaction claims %d outputs", n)
			return t
		}
		t.Outputs = make([]Output, 0, n)
		for i := 0; i < n; i++ {
			to := r.str()
			amt := r.u64()
			if r.err != nil {
				return t
			}
			t.Outputs = append(t.Outputs, Output{To: to, Amount: amt})
		}
	}

	t.AssetID = r.str()
	if r.optional() {
		t.Issue = &AssetIssue{Ticker: r.str(), Supply: r.u64()}
		if version >= storeRecordV6 {
			t.Issue.Metadata = r.hexb()
		}
	}
	if version >= storeRecordV4 && r.optional() {
		t.AssetOp = &AssetOp{Op: r.str(), Amount: r.u64(), Ticker: r.str(), IssueNonce: r.u64()}
	}

	t.PubKey = r.hexb()
	t.Signature = r.hexb()

	if r.optional() {
		threshold := int(r.u32())
		t.Multisig = &MultisigScript{Threshold: threshold, PubKeys: r.hexbs()}
	}
	t.Signatures = r.hexbs()

	if r.optional() {
		t.HTLC = &HTLCScript{
			Hash: r.hexb(), Recipient: r.hexb(), Sender: r.hexb(), Timeout: r.u64(),
		}
	}
	t.Preimage = r.hexb()

	if r.optional() {
		t.Vault = &VaultScript{Hot: r.hexb(), Cold: r.hexb(), Unlock: r.u64()}
	}

	t.FeePayer = r.str()
	t.FeePayerPubKey = r.hexb()
	t.FeePayerSig = r.hexb()

	if version >= storeRecordV6 {
		if r.optional() {
			t.Script = &ScriptAuth{Script: r.hexb(), Args: r.hexbs()}
		}
		if r.optional() {
			t.Name = &NameOp{Op: r.str(), Name: r.str(), Target: r.str(), Periods: r.u32()}
		}
	}
	return t
}

// ---------------------------------------------------------------------------

// decodeHexLower decodes a lowercase-hex string to bytes. It reports false for
// anything that is not an even-length run of [0-9a-f], so only values that
// re-encode identically are stored in the compact form.
//
// The nibble lookup is a table rather than a switch because this runs once per
// hex character of every field of every transaction — on a full block that is
// hundreds of thousands of iterations, and it showed up as the encoder being
// slower than the JSON it replaced.
var hexVal = func() [256]int8 {
	var t [256]int8
	for i := range t {
		t[i] = -1
	}
	for c := byte('0'); c <= '9'; c++ {
		t[c] = int8(c - '0')
	}
	// Uppercase is deliberately absent: it would re-encode as lowercase and so
	// change the string, which for a hash-bearing field changes the block.
	for c := byte('a'); c <= 'f'; c++ {
		t[c] = int8(c-'a') + 10
	}
	return t
}()

func decodeHexLower(s string) ([]byte, bool) {
	n := len(s)
	if n == 0 || n%2 != 0 {
		return nil, false
	}
	out := make([]byte, n/2)
	for i := 0; i < n; i += 2 {
		hi := hexVal[s[i]]
		lo := hexVal[s[i+1]]
		if hi < 0 || lo < 0 {
			return nil, false
		}
		out[i/2] = byte(hi)<<4 | byte(lo)
	}
	return out, true
}

const hexDigits = "0123456789abcdef"

func encodeHexLower(raw []byte) string {
	out := make([]byte, len(raw)*2)
	for i, b := range raw {
		out[i*2] = hexDigits[b>>4]
		out[i*2+1] = hexDigits[b&0x0f]
	}
	return string(out)
}

var errEmptyRecord = errors.New("empty store record")
