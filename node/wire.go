package node

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"

	"github.com/nexusriot/DNAS/core"
)

// The peer wire format.
//
// Messages used to be JSON objects written back to back onto the encrypted
// stream, with a json.Decoder pulling them off the other end. That meant every
// block relayed on this network was serialized to text, parsed back into
// structs, and then re-encoded to binary to be hashed — three passes over the
// data to move it one hop, with the hex-in-JSON expansion paid on the wire in
// between. Consensus and the block store have both been binary for a while;
// the transport was the last place the text form survived, and it is the one
// place the cost is paid per peer rather than once.
//
// Frames are self-describing: a format byte, a length, and a payload. The
// format byte is what makes the change survivable — a reader accepts both
// forms, so a connection carrying a JSON handshake can carry binary blocks
// afterwards without a flag day or a second port. The writer starts in JSON
// and switches once the peer has told us its protocol version, because until
// that message arrives there is nothing to base the choice on.
//
// What is NOT re-implemented here: the encoding of a block, a header or a
// transaction. Those come from core (core/wirecodec.go), which is the same
// encoding the store writes. A second binary format for a block would be a
// second thing to keep in step with the first.

const (
	// wireJSON is a JSON-encoded payload. The byte is '{' so that a frame's
	// first byte is also the first byte of the JSON itself, which keeps the
	// format legible in a packet capture and makes a misframed stream obvious.
	wireJSON byte = '{'
	// wireBinary is a length-prefixed binary payload.
	wireBinary byte = 0xB1

	// wireMinBinaryVersion is the protocol version from which a peer is known to
	// understand binary frames.
	wireMinBinaryVersion = 2
)

// msgWriter writes framed messages to a peer.
type msgWriter struct {
	w io.Writer
	// binary is set once the peer's version is known to support it. Until then
	// everything goes out as JSON, because the handshake has not yet said what
	// the other end can read.
	binary bool
}

func newMsgWriter(w io.Writer) *msgWriter { return &msgWriter{w: w} }

// useBinary switches this connection to binary frames, once the peer's
// negotiated version says it can read them.
func (mw *msgWriter) useBinary(peerVersion int) {
	if peerVersion >= wireMinBinaryVersion {
		mw.binary = true
	}
}

// Encode writes one message.
func (mw *msgWriter) Encode(m Message) error {
	var payload []byte
	var format byte
	if mw.binary {
		payload = encodeMessageBinary(m)
		format = wireBinary
	} else {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		// A Message always marshals to an object, so the leading brace is
		// redundant with the format byte and is dropped rather than sent twice.
		// The check is not decoration: silently shipping a payload whose first
		// byte the reader will replace would corrupt every message.
		if len(b) == 0 || b[0] != wireJSON {
			return fmt.Errorf("message did not marshal to a JSON object")
		}
		payload, format = b[1:], wireJSON
	}
	if len(payload) > maxFrame {
		return fmt.Errorf("outgoing message is %d bytes, over the %d frame limit", len(payload), maxFrame)
	}
	var hdr [5]byte
	hdr[0] = format
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if _, err := mw.w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := mw.w.Write(payload)
	return err
}

// peekBinaryType reads the message type out of the head of a binary frame
// without consuming it, so the per-type cap can be applied before the payload
// is allocated.
//
// The layout it relies on is encodeMessageBinary's first write: the fType tag,
// then an 8-byte length, then that many bytes of type name. Anything that does
// not match — a short read, a different first field, an implausible name
// length — returns false, and the caller falls back to the global ceiling
// rather than guessing. It must never reject a frame on its own: a wrong guess
// here would drop valid traffic, so an unrecognized head is simply unknown.
func peekBinaryType(r *bufio.Reader, length int) (MsgType, bool) {
	const tagAndLen = 1 + 8
	if length < tagAndLen {
		return "", false
	}
	head, err := r.Peek(tagAndLen)
	if err != nil || head[0] != fType {
		return "", false
	}
	n := binary.BigEndian.Uint64(head[1:])
	// A type name is a short ASCII word. Anything else is not this layout.
	if n == 0 || n > 32 || int(n) > length-tagAndLen {
		return "", false
	}
	full, err := r.Peek(tagAndLen + int(n))
	if err != nil {
		return "", false
	}
	return MsgType(full[tagAndLen:]), true
}

// jsonTypePrefix is how every JSON Message payload begins once its opening
// brace has been moved into the format byte: encoding/json writes struct fields
// in declaration order, and Type is Message's first field and never omitted.
const jsonTypePrefix = `"type":"`

// peekJSONType is peekBinaryType for the JSON format: it reads the type name
// off the head of the frame without consuming it. A head that does not match
// returns false.
func peekJSONType(r *bufio.Reader, length int) (MsgType, bool) {
	const maxName = 32
	want := len(jsonTypePrefix) + maxName + 1
	if want > length {
		want = length
	}
	if want <= len(jsonTypePrefix) {
		return "", false
	}
	head, err := r.Peek(want)
	if err != nil || string(head[:len(jsonTypePrefix)]) != jsonTypePrefix {
		return "", false
	}
	name := head[len(jsonTypePrefix):]
	for i, c := range name {
		if c == '"' {
			if i == 0 {
				return "", false
			}
			return MsgType(name[:i]), true
		}
		if c < 'a' || c > 'z' {
			return "", false
		}
	}
	return "", false
}

// msgReader reads framed messages from a peer.
type msgReader struct{ r *bufio.Reader }

func newMsgReader(r io.Reader) *msgReader {
	return &msgReader{r: bufio.NewReaderSize(r, 64<<10)}
}

// Decode reads one message, in either format.
func (mr *msgReader) Decode(m *Message) error {
	var hdr [5]byte
	if _, err := io.ReadFull(mr.r, hdr[:]); err != nil {
		return err
	}
	length := binary.BigEndian.Uint32(hdr[1:])
	// The frame bound is checked BEFORE the allocation, not after: a peer that
	// claims four gigabytes must not get four gigabytes allocated for it on the
	// strength of the claim.
	if int(length) > maxFrame {
		return fmt.Errorf("peer announced a %d-byte message, over the %d frame limit", length, maxFrame)
	}
	// And a tighter, PER-TYPE bound where the type can be known without reading
	// the body. The binary format puts the type first, so it can be peeked off
	// the buffered reader while the rest of the frame is still on the socket —
	// which is the difference between refusing a 64 MiB `ping` and allocating
	// for it first (see framecap.go).
	var (
		t     MsgType
		known bool
	)
	switch hdr[0] {
	case wireBinary:
		t, known = peekBinaryType(mr.r, int(length))
	case wireJSON:
		t, known = peekJSONType(mr.r, int(length))
	}
	if known {
		if cap := maxPayloadFor(t); int(length) > cap {
			return fmt.Errorf("peer announced a %d-byte %s message, over the %d cap for that type",
				length, t, cap)
		}
	} else if hdr[0] == wireBinary && int(length) > smallMsgCap {
		// Likewise for a binary frame: every node writes the type first and
		// every type that may be large has a short name, so a large frame
		// whose head does not read as one is refused before it is allocated.
		return fmt.Errorf("peer announced a %d-byte binary message with no leading type", length)
	} else if hdr[0] == wireJSON && int(length) > smallMsgCap {
		// A JSON frame whose head is not the layout this node writes (`"type"`
		// first, as encoding/json emits Message's first field) has no type to
		// be bounded by. Only a small one is worth decoding to find out; a large
		// one with an unreadable head is not something any node sends.
		return fmt.Errorf("peer announced a %d-byte JSON message with no leading type", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(mr.r, payload); err != nil {
		return err
	}
	switch hdr[0] {
	case wireJSON:
		// The format byte IS the JSON's opening brace, so it belongs back on
		// the front of the payload.
		full := make([]byte, 0, len(payload)+1)
		full = append(full, wireJSON)
		full = append(full, payload...)
		if err := json.Unmarshal(full, m); err != nil {
			return err
		}
		// A JSON frame has no fixed layout, so its type could not bound the
		// allocation above. Check it now: the message is refused either way,
		// just after the bytes rather than before them.
		if cap := maxPayloadFor(m.Type); len(payload) > cap {
			return fmt.Errorf("peer sent a %d-byte %s message, over the %d cap for that type",
				len(payload), m.Type, cap)
		}
		return nil
	case wireBinary:
		if err := decodeMessageBinary(payload, m); err != nil {
			return err
		}
		// The cap above was applied to the type peeked from the frame's head.
		// When that could not be read (a type name too long to be a real one),
		// nothing bounded the frame but the global ceiling: check it now, as
		// the JSON path does.
		if cap := maxPayloadFor(m.Type); len(payload) > cap {
			return fmt.Errorf("peer sent a %d-byte %s message, over the %d cap for that type",
				len(payload), short(string(m.Type)), cap)
		}
		return nil
	default:
		return fmt.Errorf("unrecognized wire frame format %#x", hdr[0])
	}
}

// Message field tags for the binary form. Fields are written as
// tag/value pairs and only when set, so an envelope carries what it uses — the
// JSON form managed that with omitempty and this has to match it or every
// message grows by the size of every field it does not use.
const (
	fType byte = iota + 1
	fPubKey
	fSig
	fAddr
	fPeers
	fVersion
	fCaps
	fNetwork
	fTime
	fTx
	fStem
	fBlock
	fTxs
	fBlocks
	_ // was fChain: the retired whole-chain message. The slot stays so later tags keep their values.
	fHeaders
	fLocator
	fHashes
	fIndexes
	fCmpct
	fIndex
	fHash
	fFrom
	fTo
	fFilters
	fCFHeaders
	fBase
	// Version 3 (protoV3): only ever written to a peer that negotiated it.
	fAddrs
	fReason
	fOf
	fFeeRate
	fNonce
	fEnd byte = 0
)

func encodeMessageBinary(m Message) []byte {
	w := &wbuf{}
	w.field(fType)
	w.str(string(m.Type))
	if m.PubKey != "" {
		w.field(fPubKey)
		w.str(m.PubKey)
	}
	if m.Sig != "" {
		w.field(fSig)
		w.str(m.Sig)
	}
	if m.Addr != "" {
		w.field(fAddr)
		w.str(m.Addr)
	}
	if len(m.Peers) > 0 {
		w.field(fPeers)
		w.strs(m.Peers)
	}
	if m.Version != 0 {
		w.field(fVersion)
		w.u64(uint64(m.Version))
	}
	if len(m.Caps) > 0 {
		w.field(fCaps)
		w.strs(m.Caps)
	}
	if m.Network != "" {
		w.field(fNetwork)
		w.str(m.Network)
	}
	if m.Time != 0 {
		w.field(fTime)
		w.u64(uint64(m.Time))
	}
	if m.Tx != nil {
		w.field(fTx)
		w.blob(core.EncodeTransaction(*m.Tx))
	}
	if m.Stem {
		w.field(fStem)
		w.u64(1)
	}
	if m.Block != nil {
		w.field(fBlock)
		w.blob(core.EncodeBlock(*m.Block))
	}
	if len(m.Txs) > 0 {
		w.field(fTxs)
		w.txs(m.Txs)
	}
	if len(m.Blocks) > 0 {
		w.field(fBlocks)
		w.blocks(m.Blocks)
	}
	if len(m.Headers) > 0 {
		w.field(fHeaders)
		w.u64(uint64(len(m.Headers)))
		for _, h := range m.Headers {
			w.blob(core.EncodeHeader(h))
		}
	}
	if len(m.Locator) > 0 {
		w.field(fLocator)
		w.strs(m.Locator)
	}
	if len(m.Filters) > 0 {
		w.field(fFilters)
		w.filters(m.Filters)
	}
	if len(m.CFHeaders) > 0 {
		w.field(fCFHeaders)
		w.strs(m.CFHeaders)
	}
	if m.Base != 0 {
		w.field(fBase)
		w.u64(m.Base)
	}
	if len(m.Hashes) > 0 {
		w.field(fHashes)
		w.strs(m.Hashes)
	}
	if len(m.Indexes) > 0 {
		w.field(fIndexes)
		w.u64(uint64(len(m.Indexes)))
		for _, i := range m.Indexes {
			w.u64(uint64(i))
		}
	}
	if m.Cmpct != nil {
		w.field(fCmpct)
		w.blob(core.EncodeHeader(m.Cmpct.Header))
		w.blob(core.EncodeTransaction(m.Cmpct.Coinbase))
		w.strs(m.Cmpct.ShortIDs)
	}
	if m.Index != 0 {
		w.field(fIndex)
		w.u64(m.Index)
	}
	if m.Hash != "" {
		w.field(fHash)
		w.str(m.Hash)
	}
	if m.From != 0 {
		w.field(fFrom)
		w.u64(m.From)
	}
	if m.To != 0 {
		w.field(fTo)
		w.u64(m.To)
	}
	if len(m.Addrs) > 0 {
		w.field(fAddrs)
		w.u64(uint64(len(m.Addrs)))
		for _, a := range m.Addrs {
			w.str(a.Addr)
			w.u64(uint64(a.Time))
			w.strs(a.Caps)
		}
	}
	if m.Reason != "" {
		w.field(fReason)
		w.str(m.Reason)
	}
	if m.Of != "" {
		w.field(fOf)
		w.str(string(m.Of))
	}
	if m.FeeRate != 0 {
		w.field(fFeeRate)
		w.u64(m.FeeRate)
	}
	if m.Nonce != 0 {
		w.field(fNonce)
		w.u64(m.Nonce)
	}
	w.field(fEnd)
	return w.b
}

func decodeMessageBinary(data []byte, m *Message) error {
	r := &rbuf{b: data}
	*m = Message{}
	for first := true; ; first = false {
		tag := r.byte()
		if r.err != nil {
			return r.err
		}
		if tag == fEnd {
			return r.err
		}
		// The type is the first field and appears once — that is how every
		// node writes it, and it is what the per-type size cap is read from
		// before the payload is allocated. A frame that names its type later,
		// or names a second one, is a frame whose cap was chosen under one
		// name and whose handler would be chosen under another.
		if (tag == fType) != first {
			return fmt.Errorf("wire message type must be the first field, once")
		}
		switch tag {
		case fType:
			m.Type = MsgType(r.str())
		case fPubKey:
			m.PubKey = r.str()
		case fSig:
			m.Sig = r.str()
		case fAddr:
			m.Addr = r.str()
		case fPeers:
			m.Peers = r.strs()
		case fVersion:
			m.Version = int(r.u64())
		case fCaps:
			m.Caps = r.strs()
		case fNetwork:
			m.Network = r.str()
		case fTime:
			m.Time = int64(r.u64())
		case fTx:
			tx, err := core.DecodeTransaction(r.blob())
			if err != nil {
				return err
			}
			m.Tx = &tx
		case fStem:
			m.Stem = r.u64() == 1
		case fBlock:
			b, err := core.DecodeBlock(r.blob())
			if err != nil {
				return err
			}
			m.Block = &b
		case fTxs:
			txs, err := r.txs()
			if err != nil {
				return err
			}
			m.Txs = txs
		case fBlocks:
			bs, err := r.blocks()
			if err != nil {
				return err
			}
			m.Blocks = bs
		case fHeaders:
			n := r.count()
			if r.err != nil {
				return r.err
			}
			hs := make([]core.Header, 0, prealloc(n))
			for i := 0; i < n; i++ {
				h, err := core.DecodeHeader(r.blob())
				if err != nil {
					return err
				}
				hs = append(hs, h)
			}
			m.Headers = hs
		case fLocator:
			m.Locator = r.strs()
		case fHashes:
			m.Hashes = r.strs()
		case fIndexes:
			n := r.count()
			if r.err != nil {
				return r.err
			}
			idx := make([]uint32, 0, prealloc(n))
			for i := 0; i < n; i++ {
				idx = append(idx, uint32(r.u64()))
			}
			m.Indexes = idx
		case fCmpct:
			h, err := core.DecodeHeader(r.blob())
			if err != nil {
				return err
			}
			cb, err := core.DecodeTransaction(r.blob())
			if err != nil {
				return err
			}
			m.Cmpct = &CompactBlock{Header: h, Coinbase: cb, ShortIDs: r.strs()}
		case fIndex:
			m.Index = r.u64()
		case fHash:
			m.Hash = r.str()
		case fFrom:
			m.From = r.u64()
		case fTo:
			m.To = r.u64()
		case fFilters:
			m.Filters = r.filters()
		case fCFHeaders:
			m.CFHeaders = r.strs()
		case fBase:
			m.Base = r.u64()
		case fAddrs:
			n := r.count()
			if r.err != nil {
				return r.err
			}
			as := make([]PeerAddr, 0, prealloc(n))
			for i := 0; i < n && r.err == nil; i++ {
				a := PeerAddr{Addr: r.str()}
				a.Time = int64(r.u64())
				a.Caps = r.strs()
				as = append(as, a)
			}
			m.Addrs = as
		case fReason:
			m.Reason = r.str()
		case fOf:
			m.Of = MsgType(r.str())
		case fFeeRate:
			m.FeeRate = r.u64()
		case fNonce:
			m.Nonce = r.u64()
		default:
			// An unknown field cannot be skipped: the length of its value is
			// not knowable without understanding the tag. A newer peer sending
			// one is a version mismatch, which the handshake is supposed to have
			// caught, so this is a protocol error rather than something to
			// tolerate silently.
			return fmt.Errorf("unrecognized wire field %#x", tag)
		}
		if r.err != nil {
			return r.err
		}
	}
}
