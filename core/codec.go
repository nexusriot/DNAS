package core

import (
	"encoding/binary"
	"encoding/hex"
)

// Canonical consensus serialization.
//
// A transaction's identity (its hash / "txid") and its fee-determining size must
// be computable identically by ANY implementation, in any language, from the
// transaction's fields alone — never depending on a particular library's JSON
// output (field ordering, escaping and omitempty rules differ across encoders and
// would silently fork the network). So Hash and Size are taken over this
// canonical, length-prefixed BINARY encoding rather than encoding/json. The wire
// format may still be JSON; the hash preimage is always these bytes.
//
// Layout: a leading version byte (so the encoding itself can evolve); integers
// big-endian fixed width; strings a 4-byte length prefix then raw bytes (so no
// value can be confused with a delimiter); optional structs a 1-byte presence
// flag then their fields; slices a 4-byte count then each element.
const txCodecVersion byte = 1

// Leading tag bytes for the optional trailing blocks of the encoding. They are
// chosen so no two optional blocks can begin with the same byte: the multi-output
// block is untagged (it predates them) and begins with the high byte of its u32
// count, which is 0x00 for any transaction that passes validation (CheckTxSanity
// bounds the count by MaxTxOutputs). Nothing weaker is needed — a transaction
// that fails validation is never applied, and a signature is only ever verified
// against the one network whose id is in the preimage.
const (
	netIDTag        byte = 1  // network id, in the signed fields
	feePayerTag     byte = 2  // fee sponsor address, in the signed fields
	feeAuthTag      byte = 3  // fee sponsor key + signature, in the authorization fields
	vaultTag        byte = 4  // vault script, in the authorization fields
	scriptTag       byte = 8  // script predicate + witness, in the authorization fields
	assetOpTag      byte = 5  // asset management operation, in the signed fields
	nftTag          byte = 6  // non-fungible issuance metadata, in the signed fields
	nameTag         byte = 7  // name-service operation, in the signed fields
	htlcDelayTag    byte = 9  // relative HTLC delay, appended only when non-zero
	issueFixedTag   byte = 10 // fixed-supply issuance, appended only when set
	stealthTag      byte = 11 // stealth ephemeral public key, appended only when present
	confidentialTag byte = 12 // confidential operation, appended only when present
)

// cbuf is a tiny append-only canonical-encoding buffer.
type cbuf struct{ b []byte }

func (c *cbuf) byte(v byte) { c.b = append(c.b, v) }

func (c *cbuf) u64(v uint64) {
	var x [8]byte
	binary.BigEndian.PutUint64(x[:], v)
	c.b = append(c.b, x[:]...)
}

func (c *cbuf) u32(v uint32) {
	var x [4]byte
	binary.BigEndian.PutUint32(x[:], v)
	c.b = append(c.b, x[:]...)
}

func (c *cbuf) str(s string) {
	c.u32(uint32(len(s)))
	c.b = append(c.b, s...)
}

func (c *cbuf) strs(ss []string) {
	c.u32(uint32(len(ss)))
	for _, s := range ss {
		c.str(s)
	}
}

// hexstr writes a byte field the way the consensus encoding has always spelled
// it: as the length-prefixed lowercase hex TEXT. The bytes are what a
// transaction holds, but the txid, the fee-bearing size and the signing
// preimage are over this text, and changing it would fork every chain.
func (c *cbuf) hexstr(h HexBytes) {
	c.u32(uint32(2 * len(h)))
	c.b = hex.AppendEncode(c.b, h)
}

func (c *cbuf) hexstrs(hs []HexBytes) {
	c.u32(uint32(len(hs)))
	for _, h := range hs {
		c.hexstr(h)
	}
}

// signedFields writes everything a sender authorizes: the fields that define the
// transfer, excluding the signature/authorization fields themselves.
func (t Transaction) signedFields(c *cbuf) {
	c.str(t.From)
	c.str(t.To)
	c.u64(t.Amount)
	c.u64(t.Fee)
	c.u64(t.Nonce)
	c.u64(t.Expiry)
	c.u64(t.LockUntil)
	c.str(t.AssetID)
	if t.Issue != nil {
		c.byte(1)
		c.str(t.Issue.Ticker)
		c.u64(t.Issue.Supply)
	} else {
		c.byte(0)
	}
	c.str(t.Memo)
	// Everything below is appended ONLY when present, so a plain single-output,
	// unsponsored transaction on mainnet encodes exactly as it did before any of
	// these existed: its txid, its signing bytes and its fee-bearing size are all
	// unchanged, and a stored chain still replays. The blocks are also mutually
	// unambiguous — each optional one begins with a distinct leading byte (see the
	// tag constants), and every field is length-prefixed, so no trailing block can
	// be confused with the content of the field before it.
	//
	// The network id binds a signature to ONE chain: the same transfer signed on
	// testnet produces a different preimage than on mainnet, so it cannot be
	// replayed across networks (see network.go). Mainnet's id is empty and writes
	// nothing.
	if id := NetworkID(); id != "" {
		c.byte(netIDTag)
		c.str(id)
	}
	if len(t.Outputs) > 0 {
		c.u32(uint32(len(t.Outputs)))
		for _, o := range t.Outputs {
			c.str(o.To)
			c.u64(o.Amount)
		}
	}
	// The fee payer is signed by the SENDER as well as by the sponsor: the sender
	// authorizes who is charged, and binding it here keeps it from being a
	// malleability handle (an unsigned field covered by the txid).
	if t.FeePayer != "" {
		c.byte(feePayerTag)
		c.str(t.FeePayer)
	}
	// An asset management operation is appended only when present, so every
	// transaction that predates it encodes byte-for-byte as it always did.
	if t.AssetOp != nil {
		c.byte(assetOpTag)
		c.str(t.AssetOp.Op)
		c.u64(t.AssetOp.Amount)
		c.str(t.AssetOp.Ticker)
		c.u64(t.AssetOp.IssueNonce)
	}
	// A non-fungible issuance appends its metadata commitment here rather than
	// extending the AssetIssue block above, so a fungible issuance encodes
	// byte-for-byte as it always did and keeps its txid.
	if t.Issue != nil && len(t.Issue.Metadata) > 0 {
		c.byte(nftTag)
		c.hexstr(t.Issue.Metadata)
	}
	// A name operation is appended only when present, for the same reason as
	// every optional block above: a transaction without one encodes, hashes and
	// signs exactly as it did before the name service existed.
	if t.Name != nil {
		c.byte(nameTag)
		c.str(t.Name.Op)
		c.str(t.Name.Name)
		c.str(t.Name.Target)
		c.u64(uint64(t.Name.Periods))
	}
	// A fixed-supply flag is appended only when set, so every issuance that
	// predates it encodes, hashes and signs exactly as it always did.
	if t.Issue != nil && t.Issue.Fixed {
		c.byte(issueFixedTag)
	}
	if len(t.Stealth) > 0 {
		c.byte(stealthTag)
		c.hexstr(t.Stealth)
	}
	if t.Confidential != nil {
		c.byte(confidentialTag)
		c.str(t.Confidential.Kind)
		c.hexstr(t.Confidential.Commit)
		c.hexstr(t.Confidential.Change)
		c.hexstr(t.Confidential.Proof)
		c.hexstr(t.Confidential.Cipher)
		c.hexstr(t.Confidential.ToPub)
	}
}

// canonicalSigningBytes is the message a sender signs: the codec version plus the
// signed fields. Because it is binary and length-prefixed, no field value can be
// confused with a delimiter (unlike the old pipe-joined string).
func (t Transaction) canonicalSigningBytes() []byte {
	c := &cbuf{}
	c.byte(txCodecVersion)
	t.signedFields(c)
	return c.b
}

// canonicalBytes is the full transaction encoding used for its hash (txid) and
// its size: the signed fields followed by the authorization fields.
func (t Transaction) canonicalBytes() []byte {
	c := &cbuf{}
	c.byte(txCodecVersion)
	t.signedFields(c)
	c.hexstr(t.PubKey)
	c.hexstr(t.Signature)
	if t.Multisig != nil {
		c.byte(1)
		c.u64(uint64(t.Multisig.Threshold))
		c.hexstrs(t.Multisig.PubKeys)
	} else {
		c.byte(0)
	}
	c.hexstrs(t.Signatures)
	if t.HTLC != nil {
		c.byte(1)
		c.hexstr(t.HTLC.Hash)
		c.hexstr(t.HTLC.Recipient)
		c.hexstr(t.HTLC.Sender)
		c.u64(t.HTLC.Timeout)
		// Appended only when set, so an HTLC that uses an absolute timeout
		// hashes and sizes exactly as it always did.
		if t.HTLC.Delay != 0 {
			c.byte(htlcDelayTag)
			c.u64(t.HTLC.Delay)
		}
	} else {
		c.byte(0)
	}
	c.hexstr(t.Preimage)
	// Appended only when present, for the same reason as the optional signed
	// blocks above: a transaction that uses neither feature encodes as it always
	// did. The sponsor's authorization is NOT part of the signing bytes (the
	// sender cannot produce it), but it is part of the txid, so it is covered by
	// the block's merkle root once mined.
	if t.FeePayer != "" {
		c.byte(feeAuthTag)
		c.hexstr(t.FeePayerPubKey)
		c.hexstr(t.FeePayerSig)
	}
	if t.Vault != nil {
		c.byte(vaultTag)
		c.hexstr(t.Vault.Hot)
		c.hexstr(t.Vault.Cold)
		c.u64(t.Vault.Unlock)
	}
	// The predicate and its witness are part of the TXID but not of the signing
	// bytes — a signature inside the witness cannot cover the witness holding
	// it. The block's merkle root covers them once mined, which is the same
	// place the multisig signatures and the sponsor's authorization are
	// covered.
	if t.Script != nil {
		c.byte(scriptTag)
		c.hexstr(t.Script.Script)
		c.hexstrs(t.Script.Args)
	}
	return c.b
}
