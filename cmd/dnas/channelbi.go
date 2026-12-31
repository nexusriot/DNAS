package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// Bidirectional payment channels.
//
// A unidirectional channel can let the balance move only one way, so the newest
// settlement is also the one that pays the receiver most and no party has a
// reason to publish an old one. Once either party can be paid, an old state
// can pay its holder MORE than the current one. Publishing that old state has
// to be punishable, or the protocol is not safe.
//
// The pieces are still ones the chain already has:
//
//   - a 2-of-2 that holds the capacity, spent at nonce 0 so only one close
//     can confirm;
//   - TWO closes per state, one for each party to broadcast. The closer's
//     balance is paid to an HTLC the closer reclaims after a timeout; the
//     other party is paid immediately. The counterparty claims the delayed
//     output at once by revealing that state's revocation preimage;
//   - revocation: moving to state N+1 reveals the preimage of state N, so a
//     close of N can be swept by the other party.
//
// Why two closes, not one. A single close that delayed BOTH outputs would let
// the cheater and the honest party race: the cheater who published an old
// state still holds the honest party's old preimage, revealed when the channel
// moved on, and could take the honest party's output too. Paying the remote
// party immediately, and delaying only the publisher, is what makes the
// penalty stick. Each party therefore holds the counterparty's signature on
// THEIR close and must not be given the counterparty's close fully signed:
// otherwise they could publish the other party's old close, which pays them
// immediately.
//
// The default timeout is an absolute height chosen when the state is signed
// (tip + delay). A channel that stays open past that height must refresh, or
// the delay on a later force-close has already expired. `-relative` (UpgradeCSV)
// measures the delay from the close's confirmation instead. `channel watch`
// refreshes an absolute channel and watches the chain for a close it must
// punish or claim. `channel settle` pays both balances immediately.
// `channel tower-export` signs justice claims a watchtower can broadcast
// without a spend key.
//
// Absolute channels need no consensus change beyond multioutput. Relative
// channels need the csv upgrade. multioutput must be active either way.

const biChannelVersion = 2

const (
	roleA = "a" // opener
	roleB = "b"
)

const defaultChannelDelay = 20

// biChannel is one party's view of a bidirectional channel.
type biChannel struct {
	Version int    `json:"version"`
	Network string `json:"network"`
	Mode    string `json:"mode"`
	Role    string `json:"role"`

	Address string   `json:"address"`
	PartyA  string   `json:"party_a"`
	PartyB  string   `json:"party_b"`
	PubKeys []string `json:"pubkeys"`

	ContribA uint64 `json:"contrib_a"`
	ContribB uint64 `json:"contrib_b"`
	Fee      uint64 `json:"fee"`
	Delay    uint64 `json:"delay"`
	// Relative is set when the delayed HTLC uses UpgradeCSV: the refund opens
	// Delay blocks after the close funds it, not at an absolute height.
	Relative bool `json:"relative,omitempty"`

	Seq     uint64 `json:"seq"`
	BalA    uint64 `json:"bal_a"`
	BalB    uint64 `json:"bal_b"`
	Timeout uint64 `json:"timeout"`

	MyRevSecret  string `json:"my_rev_secret"`
	MyRevHash    string `json:"my_rev_hash"`
	TheirRevHash string `json:"their_rev_hash"`

	// TheirRevoked maps a settled sequence number to the counterparty's
	// revocation preimage for that state, once they have revealed it.
	TheirRevoked map[string]string `json:"their_revoked,omitempty"`
	RevokedMeta  []revokedMeta     `json:"revoked_meta,omitempty"`

	// Close is MY close: the counterparty has signed it, and I add my
	// signature only when I broadcast. Holding a fully signed copy of the
	// other party's close would let me publish theirs instead of mine.
	Close *core.Transaction `json:"close,omitempty"`

	FundedA string `json:"funded_a,omitempty"`
	FundedB string `json:"funded_b,omitempty"`
	Closed  string `json:"closed,omitempty"`

	Pending *biPending `json:"pending,omitempty"`
}

// revokedMeta is what punishment needs to reconstruct a revoked state's HTLC.
type revokedMeta struct {
	Seq       uint64 `json:"seq"`
	Timeout   uint64 `json:"timeout"`
	TheirHash string `json:"their_hash"`
	TheirBal  uint64 `json:"their_bal,omitempty"`
}

type biPending struct {
	Seq          uint64            `json:"seq"`
	BalA         uint64            `json:"bal_a"`
	BalB         uint64            `json:"bal_b"`
	Timeout      uint64            `json:"timeout"`
	MyRevSecret  string            `json:"my_rev_secret"`
	MyRevHash    string            `json:"my_rev_hash"`
	TheirRevHash string            `json:"their_rev_hash"`
	Close        *core.Transaction `json:"close,omitempty"`
	IProposed    bool              `json:"i_proposed"`
}

type biOffer struct {
	Network  string           `json:"network"`
	PartyA   string           `json:"party_a"`
	PartyB   string           `json:"party_b"`
	PubKeys  []string         `json:"pubkeys"`
	ContribA uint64           `json:"contrib_a"`
	ContribB uint64           `json:"contrib_b"`
	Fee      uint64           `json:"fee"`
	Delay    uint64           `json:"delay"`
	Timeout  uint64           `json:"timeout"`
	Relative bool             `json:"relative,omitempty"`
	RevHashA string           `json:"rev_hash_a"`
	Close    core.Transaction `json:"close"`
}

type biAccept struct {
	RevHashB string           `json:"rev_hash_b"`
	Close    core.Transaction `json:"close"`
}

type biArmAck struct {
	Close core.Transaction `json:"close"`
}

type biUpdateMsg struct {
	Seq      uint64           `json:"seq"`
	BalA     uint64           `json:"bal_a"`
	BalB     uint64           `json:"bal_b"`
	Timeout  uint64           `json:"timeout"`
	RevHashA string           `json:"rev_hash_a"`
	RevHashB string           `json:"rev_hash_b"`
	Close    core.Transaction `json:"close"`
}

type biRevokeMsg struct {
	Seq      uint64            `json:"seq"`
	Preimage string            `json:"preimage"`
	Close    *core.Transaction `json:"close,omitempty"`
}

func newRevSecret() (secret, hash string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(b[:])
	return hex.EncodeToString(b[:]), hex.EncodeToString(sum[:]), nil
}

func hashOfSecret(secretHex string) (string, error) {
	raw, err := hex.DecodeString(secretHex)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (c *biChannel) myAddr() string {
	if c.Role == roleA {
		return c.PartyA
	}
	return c.PartyB
}

func (c *biChannel) theirAddr() string {
	if c.Role == roleA {
		return c.PartyB
	}
	return c.PartyA
}

func (c *biChannel) theirRole() string {
	if c.Role == roleA {
		return roleB
	}
	return roleA
}

func (c *biChannel) theirPub() string {
	for _, pub := range c.PubKeys {
		if addr, err := wallet.AddressFromPubKeyHex(pub); err == nil && addr == c.theirAddr() {
			return pub
		}
	}
	return ""
}

func (c *biChannel) pubA() string {
	for _, pub := range c.PubKeys {
		if addr, err := wallet.AddressFromPubKeyHex(pub); err == nil && addr == c.PartyA {
			return pub
		}
	}
	return ""
}

func (c *biChannel) pubB() string {
	for _, pub := range c.PubKeys {
		if addr, err := wallet.AddressFromPubKeyHex(pub); err == nil && addr == c.PartyB {
			return pub
		}
	}
	return ""
}

func (c *biChannel) capacity() uint64 {
	return c.ContribA + c.ContribB + c.Fee
}

func (c *biChannel) myContrib() uint64 {
	if c.Role == roleA {
		return c.ContribA + c.Fee
	}
	return c.ContribB
}

func (c *biChannel) fundedMine() bool {
	if c.myContrib() == 0 {
		return true
	}
	if c.Role == roleA {
		return c.FundedA != ""
	}
	return c.FundedB != ""
}

func htlcAddrFor(ownerPub, penaltyPub, revHash string, timeout uint64) (string, error) {
	// Owner is the HTLC sender (refund after timeout); the counterparty is the
	// recipient (claim with the revocation preimage).
	return wallet.HTLCAddress(revHash, penaltyPub, ownerPub, timeout)
}

func (c *biChannel) lockAddr(ownerPub, penaltyPub, revHash string, timeout uint64) (string, error) {
	if c.Relative {
		return wallet.HTLCDelayAddress(revHash, penaltyPub, ownerPub, c.Delay)
	}
	return htlcAddrFor(ownerPub, penaltyPub, revHash, timeout)
}

func hashesOf(role, myHash, theirHash string) (hashA, hashB string) {
	if role == roleA {
		return myHash, theirHash
	}
	return theirHash, myHash
}

func (c *biChannel) hashA() string {
	a, _ := hashesOf(c.Role, c.MyRevHash, c.TheirRevHash)
	return a
}

func (c *biChannel) hashB() string {
	_, b := hashesOf(c.Role, c.MyRevHash, c.TheirRevHash)
	return b
}

func (c *biChannel) addrOf(role string) string {
	if role == roleA {
		return c.PartyA
	}
	return c.PartyB
}

func (c *biChannel) pubOf(role string) string {
	if role == roleA {
		return c.pubA()
	}
	return c.pubB()
}

func (c *biChannel) balOf(role string, balA, balB uint64) uint64 {
	if role == roleA {
		return balA
	}
	return balB
}

func otherRole(role string) string {
	if role == roleA {
		return roleB
	}
	return roleA
}

// buildClose is the close `closer` would broadcast: the other party is paid
// immediately, the closer's balance sits in an HTLC the closer reclaims after
// timeout and the other party can take with the closer's revocation preimage.
func (c *biChannel) buildClose(closer string, seq, balA, balB, timeout uint64, hashA, hashB string) (core.Transaction, error) {
	if closer != roleA && closer != roleB {
		return core.Transaction{}, fmt.Errorf("unknown closer %q", closer)
	}
	if balA+balB+c.Fee < balA+balB { // overflow
		return core.Transaction{}, errors.New("balances overflow")
	}
	if balA+balB != c.ContribA+c.ContribB {
		return core.Transaction{}, fmt.Errorf("balances %s + %s do not equal the contributions",
			core.FormatAmount(balA), core.FormatAmount(balB))
	}
	// Either party may be the one who closes, so every positive balance has to
	// be large enough to sit in an HTLC and still pay the sweep fee.
	if balA > 0 && balA <= c.Fee {
		return core.Transaction{}, fmt.Errorf("party A's balance %s cannot cover the HTLC claim fee %s",
			core.FormatAmount(balA), core.FormatAmount(c.Fee))
	}
	if balB > 0 && balB <= c.Fee {
		return core.Transaction{}, fmt.Errorf("party B's balance %s cannot cover the HTLC claim fee %s",
			core.FormatAmount(balB), core.FormatAmount(c.Fee))
	}
	keys := make([]core.HexBytes, len(c.PubKeys))
	for i, k := range c.PubKeys {
		keys[i] = core.MustHex(k)
	}
	tx := core.Transaction{
		From:     c.Address,
		Fee:      c.Fee,
		Nonce:    channelNonce,
		Multisig: &core.MultisigScript{Threshold: 2, PubKeys: keys},
		Memo:     fmt.Sprintf("bi-close %s %d", closer, seq),
	}
	remote := otherRole(closer)
	remoteBal := c.balOf(remote, balA, balB)
	myBal := c.balOf(closer, balA, balB)
	revHash := hashA
	if closer == roleB {
		revHash = hashB
	}
	var outs []core.Output
	if remoteBal > 0 {
		outs = append(outs, core.Output{To: c.addrOf(remote), Amount: remoteBal})
	}
	if myBal > 0 {
		if revHash == "" {
			return core.Transaction{}, errors.New("close is missing the closer's revocation hash")
		}
		addr, err := c.lockAddr(c.pubOf(closer), c.pubOf(remote), revHash, timeout)
		if err != nil {
			return core.Transaction{}, err
		}
		outs = append(outs, core.Output{To: addr, Amount: myBal})
	}
	if len(outs) == 0 {
		return core.Transaction{}, errors.New("close pays nobody")
	}
	if len(outs) == 1 {
		tx.To, tx.Amount = outs[0].To, outs[0].Amount
	} else {
		tx.Outputs = outs
	}
	return tx, nil
}

func (c *biChannel) currentClose() (core.Transaction, error) {
	return c.buildClose(c.Role, c.Seq, c.BalA, c.BalB, c.Timeout, c.hashA(), c.hashB())
}

func (c *biChannel) theirCurrentClose() (core.Transaction, error) {
	return c.buildClose(c.theirRole(), c.Seq, c.BalA, c.BalB, c.Timeout, c.hashA(), c.hashB())
}

func (c *biChannel) armed() bool {
	if c.Close == nil {
		return false
	}
	want, err := c.currentClose()
	if err != nil {
		return false
	}
	if sameChannelTx(*c.Close, want) != nil {
		return false
	}
	// The counterparty's signature is the whole value: I can add mine at
	// broadcast time. Counting signatures would treat my own as theirs.
	return verifyChannelSignature(*c.Close, c.theirPub())
}

func writeBiChannel(path string, c *biChannel) error {
	c.Version = biChannelVersion
	c.Network = core.NetworkName()
	c.Mode = "bidirectional"
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return wallet.WriteFileAtomic(path, append(data, '\n'), 0o600)
}

func readBiChannel(path string) (*biChannel, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var probe struct {
		Version int    `json:"version"`
		Mode    string `json:"mode"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("not a channel file: %w", err)
	}
	if probe.Version != biChannelVersion || probe.Mode != "bidirectional" {
		return nil, errors.New("this is not a bidirectional channel file")
	}
	var c biChannel
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	if c.Network != "" && c.Network != core.NetworkName() {
		if err := core.SetNetwork(c.Network); err != nil {
			return nil, fmt.Errorf("channel is for network %q, which this build does not know", c.Network)
		}
	}
	if c.TheirRevoked == nil {
		c.TheirRevoked = map[string]string{}
	}
	return &c, nil
}

func newBiChannel(role string, mine *wallet.Wallet, theirPub string, contribA, contribB, fee, delay, timeout uint64, relative bool) (*biChannel, error) {
	myPub := mine.PublicKeyHex()
	if myPub == theirPub {
		return nil, errors.New("both sides of a channel cannot be the same key")
	}
	if fee == 0 {
		return nil, errors.New("the close fee must be greater than zero")
	}
	if delay == 0 {
		return nil, errors.New("the delay must be at least 1 block")
	}
	if relative {
		if delay > core.MaxCSVDelay {
			return nil, fmt.Errorf("relative delay %d exceeds the maximum %d", delay, core.MaxCSVDelay)
		}
		timeout = 0
	}
	if contribA+contribB == 0 {
		return nil, errors.New("the channel must lock a positive amount")
	}
	keys := []string{myPub, theirPub}
	sort.Strings(keys)
	addr, err := wallet.MultisigAddress(2, keys)
	if err != nil {
		return nil, err
	}
	theirAddr, err := wallet.AddressFromPubKeyHex(theirPub)
	if err != nil {
		return nil, err
	}
	c := &biChannel{
		Role: role, Address: addr, PubKeys: keys,
		ContribA: contribA, ContribB: contribB, Fee: fee, Delay: delay, Relative: relative,
		Seq: 0, BalA: contribA, BalB: contribB, Timeout: timeout,
		TheirRevoked: map[string]string{},
	}
	switch role {
	case roleA:
		c.PartyA, c.PartyB = mine.Address(), theirAddr
	case roleB:
		c.PartyA, c.PartyB = theirAddr, mine.Address()
	default:
		return nil, fmt.Errorf("unknown role %q", role)
	}
	secret, hash, err := newRevSecret()
	if err != nil {
		return nil, err
	}
	c.MyRevSecret, c.MyRevHash = secret, hash
	return c, nil
}

func checkBiClose(c *biChannel, tx core.Transaction, closer string, seq, balA, balB, timeout uint64, hashA, hashB, signerPub string) error {
	want, err := c.buildClose(closer, seq, balA, balB, timeout, hashA, hashB)
	if err != nil {
		return err
	}
	if err := sameChannelTx(tx, want); err != nil {
		return err
	}
	if signerPub != "" && !verifyChannelSignature(tx, signerPub) {
		return errors.New("close does not carry the expected signature")
	}
	return nil
}

func seqKey(seq uint64) string { return strconv.FormatUint(seq, 10) }

func (c *biChannel) theirSecret(seq uint64) (string, bool) {
	s, ok := c.TheirRevoked[seqKey(seq)]
	return s, ok && s != ""
}

func (c *biChannel) htlcOf(owner string, timeout uint64, hash string) (addr, ownerPub, penaltyPub string, err error) {
	if owner == c.PartyA {
		ownerPub, penaltyPub = c.pubA(), c.pubB()
	} else {
		ownerPub, penaltyPub = c.pubB(), c.pubA()
	}
	addr, err = c.lockAddr(ownerPub, penaltyPub, hash, timeout)
	return
}

// buildSettle is the cooperative close: both balances paid directly, no delay.
// Refused while an update is pending, because the two sides may not yet agree
// which state is current.
func (c *biChannel) buildSettle() (core.Transaction, error) {
	if c.Pending != nil {
		return core.Transaction{}, errors.New("an update is in flight")
	}
	if c.BalA+c.BalB != c.ContribA+c.ContribB {
		return core.Transaction{}, errors.New("balances do not equal the contributions")
	}
	keys := make([]core.HexBytes, len(c.PubKeys))
	for i, k := range c.PubKeys {
		keys[i] = core.MustHex(k)
	}
	tx := core.Transaction{
		From:     c.Address,
		Fee:      c.Fee,
		Nonce:    channelNonce,
		Multisig: &core.MultisigScript{Threshold: 2, PubKeys: keys},
		Memo:     fmt.Sprintf("bi-settle %d", c.Seq),
	}
	var outs []core.Output
	if c.BalA > 0 {
		outs = append(outs, core.Output{To: c.PartyA, Amount: c.BalA})
	}
	if c.BalB > 0 {
		outs = append(outs, core.Output{To: c.PartyB, Amount: c.BalB})
	}
	if len(outs) == 0 {
		return core.Transaction{}, errors.New("settle pays nobody")
	}
	if len(outs) == 1 {
		tx.To, tx.Amount = outs[0].To, outs[0].Amount
	} else {
		tx.Outputs = outs
	}
	return tx, nil
}
