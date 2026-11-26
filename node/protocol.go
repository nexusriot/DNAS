package node

import "github.com/nexusriot/DNAS/core"

// MsgType tags a P2P message.
type MsgType string

const (
	MsgIdentity MsgType = "identity" // authenticated node identity (post-handshake)
	MsgHello    MsgType = "hello"    // announce our advertised address
	MsgGetPeers MsgType = "getpeers" // request the peer's known addresses
	MsgPeers    MsgType = "peers"    // known peer addresses (for discovery)
	MsgTx       MsgType = "tx"       // a pending transaction (pushed in full)

	// Transaction propagation by announcement. Pushing every transaction to every
	// peer means each one crosses each link once per peer, whether or not the peer
	// already has it — on a well-connected node that is the same body sent eight
	// times over. Announcing a 64-character hash and letting a peer ask for what it
	// lacks replaces all but one of those copies with 64 bytes.
	MsgTxInv MsgType = "txinv" // announce pending transactions by hash
	MsgGetTx MsgType = "gettx" // request transaction bodies by hash
	MsgTxs   MsgType = "txs"   // the requested bodies

	// Mempool reconciliation: ask a peer for what it has pending. Transactions are
	// otherwise only ever PUSHED as they arrive, so a node that starts up after a
	// payment was broadcast never learns of it until someone rebroadcasts or it is
	// mined — and a miner that just joined builds emptier blocks than it should.
	MsgGetMempool MsgType = "getmempool"
	MsgMempool    MsgType = "mempool"

	// Block propagation: announce a hash, let peers pull the body they lack.
	MsgInv     MsgType = "inv"     // announce a block (index + hash)
	MsgGetData MsgType = "getdata" // request a block body by index
	MsgBlock   MsgType = "block"   // a single block body

	// Compact block relay: send the header and 8-byte short ids instead of the
	// bodies, so a peer rebuilds the block from transactions it already has and
	// asks only for the ones it is missing (see compactblock.go).
	MsgCmpctBlock  MsgType = "cmpctblock"  // header + coinbase + short ids
	MsgGetBlockTxn MsgType = "getblocktxn" // request block transactions by position
	MsgBlockTxn    MsgType = "blocktxn"    // the requested block transactions

	// Headers-first, ranged catch-up sync.
	MsgGetHeaders MsgType = "getheaders" // request headers starting at an index
	MsgHeaders    MsgType = "headers"    // a batch of headers
	MsgGetBlocks  MsgType = "getblocks"  // request a range of block bodies
	MsgBlocks     MsgType = "blocks"     // a batch of block bodies

	// Compact filters over the wire (BIP157/158-shaped), gated on CapCFilters.
	MsgGetCFilters  MsgType = "getcfilters"  // request filters for a height range
	MsgCFilters     MsgType = "cfilters"     // the filters for that range
	MsgGetCFHeaders MsgType = "getcfheaders" // request the filter-header chain
	MsgCFHeaders    MsgType = "cfheaders"    // that stretch of the filter-header chain

	// There is deliberately no whole-chain message. "getchain"/"chain" used to
	// be the fallback for a fork the ranged path could not resolve: every block
	// a node had, in one frame, with no natural size. A fork is now resolved by
	// ranges of its suffix (forksync.go), and a node sent either type ignores it
	// like any other it does not know.

	// Liveness keepalive: an idle peer is pinged and expected to pong, so a
	// half-open connection (a peer that died without closing) is detected and
	// dropped instead of holding a goroutine and peer slot forever.
	MsgPing MsgType = "ping"
	MsgPong MsgType = "pong"

	// MsgVersion carries the wire-protocol version and capability list, exchanged
	// once right after the authenticated handshake so incompatible peers are
	// dropped and optional features (e.g. Dandelion++) can be negotiated.
	MsgVersion MsgType = "version"
)

// Protocol version and capabilities.
const (
	// ProtocolVersion is the wire-protocol version this node speaks; peers below
	// MinProtocolVersion are dropped. Capability strings let features roll out
	// without a version bump.
	ProtocolVersion    = 2
	MinProtocolVersion = 1

	// CapDandelion advertises support for Dandelion++ stem/fluff transaction relay.
	CapDandelion = "dand"
	// CapMempool advertises that the peer answers MsgGetMempool. Gating on a
	// capability rather than the version number means a node that does not want to
	// serve its pool simply stops advertising it.
	CapMempool = "mpool"
	// CapTxInv advertises that the peer understands announcement-based transaction
	// relay (MsgTxInv/MsgGetTx/MsgTxs). A peer that does not advertise it keeps
	// receiving full pushes, so an older node loses nothing and the rollout needs
	// no flag day.
	CapTxInv = "txinv"
	// CapCFilters advertises that the peer serves compact filters and the
	// filter-header chain over the WIRE (MsgGetCFilters/MsgGetCFHeaders).
	//
	// Until this existed a light client could only get filters over a node's
	// HTTP API, which made it a client OF one node rather than a participant in
	// the network. That matters for the thing filters are for: a non-match is a
	// proof of non-inclusion, and the eclipse argument that makes such a proof
	// trustworthy is "ask several independent peers" — which a client that
	// cannot speak the peer protocol has no way to do.
	CapCFilters = "cf"
)

// Protocol limits (caps on what a single message may carry, to bound work).
const (
	maxGossipPeers  = 256
	maxHeadersBatch = 2000
	maxBlocksBatch  = 256
	// maxMempoolBatch bounds how many pending transactions one mempool answer
	// carries, so serving a peer's pool request cannot be turned into an unbounded
	// message (the pool itself holds up to core.DefaultMempoolSize).
	maxMempoolBatch = 256
	// maxTxInvBatch bounds one announcement or request. A peer could otherwise
	// name a million hashes in a single message and make us allocate a reply for
	// each before anything has been validated.
	maxTxInvBatch = 512
	// maxCFilterBatch bounds one filter answer. A filter is proportional to the
	// number of addresses its block touched, so a batch is bounded by blocks
	// rather than bytes; this is deliberately smaller than maxBlocksBatch because
	// a client walking filters is doing it to AVOID downloading blocks, and a
	// smaller window keeps the answer latency low.
	maxCFilterBatch = 128
	// maxCFHeaderBatch bounds one filter-header answer. Headers are 64-character
	// digests, so this stays small even at the cap.
	maxCFHeaderBatch = 2000
)

// Message is the single JSON envelope exchanged between peers over the
// encrypted connection. Only the fields relevant to Type are set.
type Message struct {
	Type MsgType `json:"type"`

	// identity
	PubKey string `json:"pubkey,omitempty"`
	Sig    string `json:"sig,omitempty"`

	// discovery
	Addr  string   `json:"addr,omitempty"`
	Peers []string `json:"peers,omitempty"`

	// version / capability negotiation
	Version int      `json:"version,omitempty"`
	Caps    []string `json:"caps,omitempty"`
	// Network is the peer's network name (mainnet/testnet/regtest). Nodes on
	// different networks have different genesis blocks and incompatible
	// signatures, so they disconnect here rather than failing to converge later.
	// An empty value comes from a pre-network peer and is read as mainnet.
	Network string `json:"network,omitempty"`
	// Time is the peer's own Unix clock at handshake. Nodes take the MEDIAN of
	// their peers' offsets and apply it (bounded) when validating timestamps, so
	// one machine's wrong clock does not isolate it from the chain. Zero means a
	// peer that predates the field, and contributes no sample.
	Time int64 `json:"time,omitempty"`

	// transactions / blocks
	Tx    *core.Transaction `json:"tx,omitempty"`
	Stem  bool              `json:"stem,omitempty"` // Dandelion++: tx still in the private stem phase
	Block *core.Block       `json:"block,omitempty"`

	Txs    []core.Transaction `json:"txs,omitempty"` // a batch of pending transactions
	Blocks []core.Block       `json:"blocks,omitempty"`

	// headers-first sync
	Headers []core.Header `json:"headers,omitempty"`
	Locator []string      `json:"locator,omitempty"` // block-locator for fork discovery

	// inventory / ranges
	// Hashes carries transaction ids for MsgTxInv (here they are) and MsgGetTx
	// (send me these), bounded by maxTxInvBatch.
	Hashes []string `json:"hashes,omitempty"`
	// Indexes carries POSITIONS in a block's transaction list, for the compact
	// block round trip (MsgGetBlockTxn).
	Indexes []uint32      `json:"indexes,omitempty"`
	Cmpct   *CompactBlock `json:"cmpct,omitempty"`
	Index   uint64        `json:"index,omitempty"`
	Hash    string        `json:"hash,omitempty"`
	From    uint64        `json:"from,omitempty"`
	To      uint64        `json:"to,omitempty"`

	// compact filters (CapCFilters)
	Filters []core.BlockFilter `json:"filters,omitempty"`
	// CFHeaders is a stretch of the filter-header chain, starting at From.
	CFHeaders []string `json:"cfheaders,omitempty"`
	// Base is the lowest height this peer can answer filter questions for. A
	// pruned or fast-synced node never saw the bodies below it and so cannot
	// fold their commitments — and must say so rather than answer with an empty
	// set, because an empty filter is a proof of ABSENCE and would tell a client
	// its address is provably not in a block this node simply cannot read.
	Base uint64 `json:"base,omitempty"`
}
