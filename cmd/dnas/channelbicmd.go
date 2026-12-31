package main

import (
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

func biOpen(args []string) {
	fs := flag.NewFlagSet("channel open", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	keyFile := fs.String("key", "", "your wallet key file")
	peerPub := fs.String("peer-pubkey", "", "the counterparty's public key (hex)")
	amount := fs.String("amount", "", "your contribution, in DNAS")
	peerAmount := fs.String("peer-amount", "0", "their contribution, in DNAS")
	feeStr := fs.String("fee", "0.001", "fee reserved for the close and for each HTLC sweep, in DNAS")
	delay := fs.Uint64("delay", defaultChannelDelay, "blocks after a force-close before delayed outputs can be claimed")
	relative := fs.Bool("relative", false, "measure the delay from the close's confirmation (needs the csv upgrade)")
	out := fs.String("o", "channel.json", "where to write the channel")
	offerOut := fs.String("offer-out", "channel-offer.json", "where to write the offer for the counterparty")
	_ = fs.Parse(args)

	if *keyFile == "" || *peerPub == "" || *amount == "" {
		fmt.Println("usage: dnas channel open -bidirectional -key W.json -peer-pubkey PK -amount A [-peer-amount B] [-fee F] [-delay N] [-relative]")
		exitCode(2)
		return
	}
	base := ensureHTTP(*apiAddr)
	adoptNetwork(base)
	contribA, err := core.ParseAmount(*amount)
	if err != nil {
		log.Fatalf("amount: %v", err)
	}
	contribB, err := core.ParseAmount(*peerAmount)
	if err != nil {
		log.Fatalf("peer-amount: %v", err)
	}
	fee, err := core.ParseAmount(*feeStr)
	if err != nil {
		log.Fatalf("fee: %v", err)
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	height, err := tipHeight(base)
	if err != nil {
		log.Fatalf("ask the node for the tip: %v", err)
	}
	timeout := height + *delay
	if *relative {
		if err := requireCSV(base); err != nil {
			log.Fatal(err)
		}
		timeout = 0
	}
	c, err := newBiChannel(roleA, w, *peerPub, contribA, contribB, fee, *delay, timeout, *relative)
	if err != nil {
		log.Fatalf("open: %v", err)
	}
	// Unsigned: if I signed my close now, the counterparty could keep a fully
	// signed copy and later publish it instead of their own.
	closeTx, err := c.currentClose()
	if err != nil {
		log.Fatalf("close: %v", err)
	}
	c.Close = &closeTx
	if err := writeBiChannel(*out, c); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	offer := biOffer{
		Network: core.NetworkName(), PartyA: c.PartyA, PartyB: c.PartyB, PubKeys: c.PubKeys,
		ContribA: c.ContribA, ContribB: c.ContribB, Fee: c.Fee, Delay: c.Delay, Timeout: c.Timeout, Relative: c.Relative,
		RevHashA: c.MyRevHash, Close: closeTx,
	}
	if err := writeJSONFile(*offerOut, offer); err != nil {
		log.Fatalf("write %s: %v", *offerOut, err)
	}
	fmt.Printf("bidirectional channel %s\n", c.Address)
	fmt.Printf("  you contribute   %s (+ %s fee)\n", core.FormatAmount(c.ContribA), core.FormatAmount(c.Fee))
	fmt.Printf("  they contribute  %s\n", core.FormatAmount(c.ContribB))
	if c.Relative {
		fmt.Printf("  delay            %d blocks after a force-close confirms\n", c.Delay)
	} else {
		fmt.Printf("  delay            %d blocks (timeout height %d)\n", c.Delay, c.Timeout)
	}
	fmt.Printf("\nwrote %s and %s\n", *out, *offerOut)
	fmt.Printf("NEXT: send %s to the counterparty; they run\n", *offerOut)
	fmt.Printf("  dnas channel countersign -bidirectional -in %s -key THEIR.json\n", *offerOut)
	fmt.Println("Do NOT fund until you have armed their countersigned close.")
}

func biCountersign(args []string) {
	fs := flag.NewFlagSet("channel countersign", flag.ExitOnError)
	keyFile := fs.String("key", "", "your wallet key file")
	in := fs.String("in", "channel-offer.json", "the offer")
	out := fs.String("o", "channel-accept.json", "where to write the countersigned close")
	channelOut := fs.String("channel-out", "channel.json", "where to write your view of the channel")
	_ = fs.Parse(args)
	if *keyFile == "" {
		fmt.Println("usage: dnas channel countersign -bidirectional -in channel-offer.json -key W.json")
		exitCode(2)
		return
	}
	var offer biOffer
	if err := readJSONFile(*in, &offer); err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if offer.Network != "" && offer.Network != core.NetworkName() {
		if err := core.SetNetwork(offer.Network); err != nil {
			log.Fatalf("offer network: %v", err)
		}
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	openerPub := ""
	for _, pub := range offer.PubKeys {
		if pub != w.PublicKeyHex() {
			openerPub = pub
		}
	}
	c, err := newBiChannel(roleB, w, openerPub, offer.ContribA, offer.ContribB, offer.Fee, offer.Delay, offer.Timeout, offer.Relative)
	if err != nil {
		log.Fatalf("refusing to sign: %v", err)
	}
	if c.PartyA != offer.PartyA || c.PartyB != offer.PartyB {
		log.Fatal("the offer's parties do not match these keys")
	}
	c.TheirRevHash = offer.RevHashA
	if err := checkBiClose(c, offer.Close, roleA, c.Seq, c.BalA, c.BalB, c.Timeout, c.hashA(), c.hashB(), ""); err != nil {
		log.Fatalf("the offer's close is not the one this channel defines: %v", err)
	}
	// Sign the OPENER's close and send that signature back. I do not keep a
	// copy they have signed: I will hold my own close, once they sign it.
	theirClose := offer.Close
	if err := signChannelTx(&theirClose, w); err != nil {
		log.Fatalf("sign: %v", err)
	}
	myClose, err := c.currentClose()
	if err != nil {
		log.Fatalf("close: %v", err)
	}
	c.Close = &myClose
	if err := writeBiChannel(*channelOut, c); err != nil {
		log.Fatalf("write %s: %v", *channelOut, err)
	}
	acc := biAccept{RevHashB: c.MyRevHash, Close: theirClose}
	if err := writeJSONFile(*out, acc); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	fmt.Printf("countersigned the opening close of %s\n", short(c.Address))
	fmt.Printf("wrote %s — send it back — and %s\n", *out, *channelOut)
	fmt.Println("NEXT: they run `dnas channel arm -accept`, then you run")
	fmt.Println("  dnas channel arm -in YOUR-channel.json -ack channel-arm-ack.json")
	fmt.Println("Do NOT fund until your own close is armed.")
}

func biArm(args []string) {
	fs := flag.NewFlagSet("channel arm", flag.ExitOnError)
	in := fs.String("in", "channel.json", "the channel")
	accIn := fs.String("accept", "channel-accept.json", "the countersigned close (opener)")
	ackOut := fs.String("ack-out", "channel-arm-ack.json", "where the opener writes the counterparty's close")
	ackIn := fs.String("ack", "", "the opener's signature on your close (counterparty)")
	keyFile := fs.String("key", "", "your wallet key file")
	_ = fs.Parse(args)
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if *keyFile == "" {
		fmt.Println("usage: dnas channel arm -in channel.json -key W.json [-accept channel-accept.json | -ack channel-arm-ack.json]")
		exitCode(2)
		return
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	if c.myAddr() != w.Address() {
		log.Fatal("this key is not a party to the channel")
	}
	if *ackIn != "" || c.Role == roleB {
		biArmCounterparty(c, *in, *ackIn)
		return
	}
	var acc biAccept
	if err := readJSONFile(*accIn, &acc); err != nil {
		log.Fatalf("read %s: %v", *accIn, err)
	}
	c.TheirRevHash = acc.RevHashB
	if err := checkBiClose(c, acc.Close, roleA, c.Seq, c.BalA, c.BalB, c.Timeout, c.hashA(), c.hashB(), c.theirPub()); err != nil {
		log.Fatalf("this is not a usable close: %v", err)
	}
	c.Close = &acc.Close
	theirClose, err := c.theirCurrentClose()
	if err != nil {
		log.Fatalf("close: %v", err)
	}
	if err := signChannelTx(&theirClose, w); err != nil {
		log.Fatalf("sign: %v", err)
	}
	if err := writeBiChannel(*in, c); err != nil {
		log.Fatalf("write %s: %v", *in, err)
	}
	if err := writeJSONFile(*ackOut, biArmAck{Close: theirClose}); err != nil {
		log.Fatalf("write %s: %v", *ackOut, err)
	}
	fmt.Println("armed: you hold their signature on your opening close")
	fmt.Printf("wrote %s — send it to the counterparty so they can arm theirs\n", *ackOut)
	fmt.Println("each party now funds their own contribution with `dnas channel fund`")
}

func biArmCounterparty(c *biChannel, path, ackPath string) {
	if ackPath == "" {
		ackPath = "channel-arm-ack.json"
	}
	var ack biArmAck
	if err := readJSONFile(ackPath, &ack); err != nil {
		log.Fatalf("read %s: %v", ackPath, err)
	}
	if err := checkBiClose(c, ack.Close, c.Role, c.Seq, c.BalA, c.BalB, c.Timeout, c.hashA(), c.hashB(), c.theirPub()); err != nil {
		log.Fatalf("this is not a usable close: %v", err)
	}
	c.Close = &ack.Close
	if err := writeBiChannel(path, c); err != nil {
		log.Fatalf("write %s: %v", path, err)
	}
	fmt.Println("armed: you hold their signature on your opening close")
	fmt.Println("each party now funds their own contribution with `dnas channel fund`")
}

func biFund(args []string) {
	fs := flag.NewFlagSet("channel fund", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "channel.json", "the channel")
	keyFile := fs.String("key", "", "your wallet key file")
	_ = fs.Parse(args)
	if *keyFile == "" {
		fmt.Println("usage: dnas channel fund -in channel.json -key W.json")
		exitCode(2)
		return
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if c.myAddr() != w.Address() {
		log.Fatal("this key is not a party to the channel")
	}
	if c.fundedMine() {
		log.Fatal("you have already funded this channel")
	}
	if !c.armed() {
		log.Fatal("refusing to fund: you do not hold their signature on your opening close")
	}
	need := c.myContrib()
	if need == 0 {
		if c.Role == roleA {
			c.FundedA = "none"
		} else {
			c.FundedB = "none"
		}
		if err := writeBiChannel(*in, c); err != nil {
			log.Fatalf("write %s: %v", *in, err)
		}
		fmt.Println("you contribute nothing; nothing to fund")
		return
	}
	base := ensureHTTP(*apiAddr)
	acc, err := provenAccount(base, w.Address())
	if err != nil {
		log.Fatalf("could not prove your account state: %v", err)
	}
	chAcc, err := provenAccount(base, c.Address)
	if err != nil {
		log.Fatalf("could not prove the channel account's state: %v", err)
	}
	// The second funder arrives after the first contribution is already there,
	// so an empty address is not required — only that nonce 0 is still unspent
	// and the balance has not grown past what this channel is about to hold.
	if chAcc.Nonce != channelNonce {
		log.Fatalf("refusing to fund %s: the channel address has already been spent from", short(c.Address))
	}
	if chAcc.Balance+need > c.capacity() {
		log.Fatalf("refusing to fund %s: it already holds %s, and this channel's capacity is %s",
			short(c.Address), core.FormatAmount(chAcc.Balance), core.FormatAmount(c.capacity()))
	}
	payFee := c.Fee
	if acc.Balance < need+payFee {
		log.Fatalf("insufficient balance: have %s, need %s",
			core.FormatAmount(acc.Balance), core.FormatAmount(need+payFee))
	}
	tx := core.Transaction{
		From: w.Address(), To: c.Address, Amount: need,
		Fee: payFee, Nonce: acc.Nonce, Memo: "bi-channel funding",
	}
	if err := tx.Sign(w); err != nil {
		log.Fatalf("sign: %v", err)
	}
	if err := postJSON(base+"/tx", tx); err != nil {
		log.Fatalf("rejected: %v", err)
	}
	if c.Role == roleA {
		c.FundedA = tx.Hash()
	} else {
		c.FundedB = tx.Hash()
	}
	if err := writeBiChannel(*in, c); err != nil {
		log.Fatalf("write %s: %v", *in, err)
	}
	fmt.Printf("funded %s with %s (tx %s)\n", short(c.Address), core.FormatAmount(need), short(tx.Hash()))
}

func biPay(args []string) {
	fs := flag.NewFlagSet("channel pay", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "channel.json", "the channel")
	keyFile := fs.String("key", "", "your wallet key file")
	amount := fs.String("amount", "", "how much to pay the counterparty, in DNAS")
	refresh := fs.Bool("refresh", false, "re-sign the current balances with a later timeout (absolute channels)")
	out := fs.String("o", "channel-update.json", "where to write the proposed update")
	_ = fs.Parse(args)
	if *keyFile == "" || (*amount == "" && !*refresh) {
		fmt.Println("usage: dnas channel pay -in channel.json -key W.json (-amount A | -refresh)")
		exitCode(2)
		return
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if c.myAddr() != w.Address() {
		log.Fatal("this key is not a party to the channel")
	}
	if c.Pending != nil {
		log.Fatal("an update is already in flight; finish the revoke handshake first")
	}
	if !c.armed() {
		log.Fatal("the channel is not armed")
	}
	if *refresh && c.Relative {
		log.Fatal("a relative channel does not expire; refresh is only for absolute timeouts")
	}
	base := ensureHTTP(*apiAddr)
	height, err := tipHeight(base)
	if err != nil {
		log.Fatalf("tip: %v", err)
	}
	balA, balB := c.BalA, c.BalB
	if !*refresh {
		pay, err := core.ParseAmount(*amount)
		if err != nil {
			log.Fatalf("amount: %v", err)
		}
		if pay == 0 {
			log.Fatal("amount must be greater than zero")
		}
		if c.Role == roleA {
			if c.BalA < pay {
				log.Fatalf("you hold %s, cannot pay %s", core.FormatAmount(c.BalA), core.FormatAmount(pay))
			}
			balA, balB = c.BalA-pay, c.BalB+pay
		} else {
			if c.BalB < pay {
				log.Fatalf("you hold %s, cannot pay %s", core.FormatAmount(c.BalB), core.FormatAmount(pay))
			}
			balB, balA = c.BalB-pay, c.BalA+pay
		}
	}
	secret, hash, err := newRevSecret()
	if err != nil {
		log.Fatal(err)
	}
	timeout := height + c.Delay
	if c.Relative {
		timeout = 0
	}
	pending := &biPending{
		Seq: c.Seq + 1, BalA: balA, BalB: balB, Timeout: timeout,
		MyRevSecret: secret, MyRevHash: hash, IProposed: true,
	}
	c.Pending = pending
	// Their new hash is not known until they accept; the close is built then.
	if err := writeBiChannel(*in, c); err != nil {
		log.Fatalf("write %s: %v", *in, err)
	}
	msg := biUpdateMsg{
		Seq: pending.Seq, BalA: balA, BalB: balB, Timeout: timeout,
	}
	if c.Role == roleA {
		msg.RevHashA = hash
	} else {
		msg.RevHashB = hash
	}
	if err := writeJSONFile(*out, msg); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	if c.Relative {
		fmt.Printf("proposed state %d: A %s, B %s, relative delay %d\n",
			pending.Seq, core.FormatAmount(balA), core.FormatAmount(balB), c.Delay)
	} else {
		fmt.Printf("proposed state %d: A %s, B %s, timeout %d\n",
			pending.Seq, core.FormatAmount(balA), core.FormatAmount(balB), timeout)
	}
	fmt.Printf("wrote %s — send it to the counterparty; they run `dnas channel accept`\n", *out)
}

func biAcceptUpdate(args []string) {
	fs := flag.NewFlagSet("channel accept", flag.ExitOnError)
	apiAddr := fs.String("api", "", "node HTTP API address: also prove the channel is funded")
	in := fs.String("in", "channel.json", "the channel")
	keyFile := fs.String("key", "", "your wallet key file")
	updIn := fs.String("update", "channel-update.json", "the proposed update")
	out := fs.String("o", "channel-update-accept.json", "where to write the signed close")
	_ = fs.Parse(args)
	if *keyFile == "" {
		fmt.Println("usage: dnas channel accept -in channel.json -key W.json -update channel-update.json")
		exitCode(2)
		return
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if c.myAddr() != w.Address() {
		log.Fatal("this key is not a party to the channel")
	}
	if c.Pending != nil {
		log.Fatal("an update is already in flight")
	}
	var msg biUpdateMsg
	if err := readJSONFile(*updIn, &msg); err != nil {
		log.Fatalf("read %s: %v", *updIn, err)
	}
	if msg.Seq != c.Seq+1 {
		log.Fatalf("update seq %d, want %d", msg.Seq, c.Seq+1)
	}
	if msg.BalA+msg.BalB != c.ContribA+c.ContribB {
		log.Fatal("update does not conserve the channel balance")
	}
	theirHash := msg.RevHashA
	if c.Role == roleA {
		theirHash = msg.RevHashB
	}
	if theirHash == "" {
		log.Fatal("update is missing the proposer's new revocation hash")
	}
	if *apiAddr != "" {
		base := ensureHTTP(*apiAddr)
		chAcc, err := provenAccount(base, c.Address)
		if err != nil {
			log.Fatalf("prove channel: %v", err)
		}
		if chAcc.Balance < c.capacity() || chAcc.Nonce != 0 {
			log.Fatal("the channel is not fully funded, or has already been closed")
		}
	}
	secret, hash, err := newRevSecret()
	if err != nil {
		log.Fatal(err)
	}
	pending := &biPending{
		Seq: msg.Seq, BalA: msg.BalA, BalB: msg.BalB, Timeout: msg.Timeout,
		MyRevSecret: secret, MyRevHash: hash, TheirRevHash: theirHash,
	}
	hashA, hashB := hashesOf(c.Role, pending.MyRevHash, pending.TheirRevHash)
	// Sign THEIR new close (the proposer's) and send that signature. Mine
	// waits for theirs.
	theirClose, err := c.buildClose(c.theirRole(), pending.Seq, pending.BalA, pending.BalB, pending.Timeout, hashA, hashB)
	if err != nil {
		log.Fatalf("close: %v", err)
	}
	if err := signChannelTx(&theirClose, w); err != nil {
		log.Fatalf("sign: %v", err)
	}
	c.Pending = pending
	if err := writeBiChannel(*in, c); err != nil {
		log.Fatalf("write %s: %v", *in, err)
	}
	reply := biUpdateMsg{
		Seq: pending.Seq, BalA: pending.BalA, BalB: pending.BalB, Timeout: pending.Timeout,
		Close: theirClose,
	}
	if c.Role == roleA {
		reply.RevHashA, reply.RevHashB = pending.MyRevHash, pending.TheirRevHash
	} else {
		reply.RevHashA, reply.RevHashB = pending.TheirRevHash, pending.MyRevHash
	}
	if err := writeJSONFile(*out, reply); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	fmt.Printf("accepted state %d; wrote %s\n", pending.Seq, *out)
	fmt.Println("NEXT: the proposer runs `dnas channel commit -accept` with that file")
}

func biCommit(args []string) {
	fs := flag.NewFlagSet("channel commit", flag.ExitOnError)
	in := fs.String("in", "channel.json", "the channel")
	keyFile := fs.String("key", "", "your wallet key file")
	accIn := fs.String("accept", "channel-update-accept.json", "the counterparty's signed close")
	out := fs.String("o", "channel-revoke.json", "where to write your revocation of the previous state")
	_ = fs.Parse(args)
	if *keyFile == "" {
		fmt.Println("usage: dnas channel commit -in channel.json -key W.json -accept channel-update-accept.json")
		exitCode(2)
		return
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if c.myAddr() != w.Address() {
		log.Fatal("this key is not a party to the channel")
	}
	if c.Pending == nil || !c.Pending.IProposed {
		log.Fatal("no proposed update to commit")
	}
	var msg biUpdateMsg
	if err := readJSONFile(*accIn, &msg); err != nil {
		log.Fatalf("read %s: %v", *accIn, err)
	}
	theirHash := msg.RevHashB
	if c.Role == roleB {
		theirHash = msg.RevHashA
	}
	if theirHash == "" {
		log.Fatal("accept is missing the counterparty's new revocation hash")
	}
	p := c.Pending
	p.TheirRevHash = theirHash
	hashA, hashB := hashesOf(c.Role, p.MyRevHash, p.TheirRevHash)
	if err := checkBiClose(c, msg.Close, c.Role, p.Seq, p.BalA, p.BalB, p.Timeout, hashA, hashB, c.theirPub()); err != nil {
		log.Fatalf("accepted close refused: %v", err)
	}
	p.Close = &msg.Close
	// Sign THEIR new close so they can hold it, and reveal the previous
	// state's secret now that I hold a close for the new one.
	theirClose, err := c.buildClose(c.theirRole(), p.Seq, p.BalA, p.BalB, p.Timeout, hashA, hashB)
	if err != nil {
		log.Fatalf("close: %v", err)
	}
	if err := signChannelTx(&theirClose, w); err != nil {
		log.Fatalf("sign: %v", err)
	}
	rev := biRevokeMsg{Seq: c.Seq, Preimage: c.MyRevSecret, Close: &theirClose}
	if err := writeJSONFile(*out, rev); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	if err := writeBiChannel(*in, c); err != nil {
		log.Fatalf("write %s: %v", *in, err)
	}
	fmt.Printf("committed state %d; wrote %s (your revocation of state %d)\n", p.Seq, *out, c.Seq)
	fmt.Println("NEXT: the counterparty runs `dnas channel finish -revoke`")
}

func biFinish(args []string) {
	fs := flag.NewFlagSet("channel finish", flag.ExitOnError)
	in := fs.String("in", "channel.json", "the channel")
	revIn := fs.String("revoke", "channel-revoke.json", "the proposer's revocation of the previous state")
	out := fs.String("o", "channel-revoke-ack.json", "where to write your revocation of the previous state")
	_ = fs.Parse(args)
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if c.Pending == nil || c.Pending.IProposed {
		log.Fatal("no accepted update to finish")
	}
	var rev biRevokeMsg
	if err := readJSONFile(*revIn, &rev); err != nil {
		log.Fatalf("read %s: %v", *revIn, err)
	}
	if rev.Seq != c.Seq {
		log.Fatalf("revocation is for state %d, current is %d", rev.Seq, c.Seq)
	}
	got, err := hashOfSecret(rev.Preimage)
	if err != nil || got != c.TheirRevHash {
		log.Fatal("revocation preimage does not match the previous state's hash")
	}
	if rev.Close == nil {
		log.Fatal("revocation is missing their signature on your new close")
	}
	p := c.Pending
	hashA, hashB := hashesOf(c.Role, p.MyRevHash, p.TheirRevHash)
	if err := checkBiClose(c, *rev.Close, c.Role, p.Seq, p.BalA, p.BalB, p.Timeout, hashA, hashB, c.theirPub()); err != nil {
		log.Fatalf("their signature is not on the close this update defines: %v", err)
	}
	c.TheirRevoked[seqKey(c.Seq)] = rev.Preimage
	p.Close = rev.Close
	ack := biRevokeMsg{Seq: c.Seq, Preimage: c.MyRevSecret}
	promotePending(c)
	if err := writeJSONFile(*out, ack); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	if err := writeBiChannel(*in, c); err != nil {
		log.Fatalf("write %s: %v", *in, err)
	}
	fmt.Printf("settled state %d: A %s, B %s\n", c.Seq, core.FormatAmount(c.BalA), core.FormatAmount(c.BalB))
	fmt.Printf("wrote %s — send it back so they can finish\n", *out)
}

func biDone(args []string) {
	fs := flag.NewFlagSet("channel done", flag.ExitOnError)
	in := fs.String("in", "channel.json", "the channel")
	ackIn := fs.String("ack", "channel-revoke-ack.json", "the counterparty's revocation")
	_ = fs.Parse(args)
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if c.Pending == nil || !c.Pending.IProposed {
		log.Fatal("no committed update to finish")
	}
	if c.Pending.Close == nil {
		log.Fatal("commit did not store the new close")
	}
	var ack biRevokeMsg
	if err := readJSONFile(*ackIn, &ack); err != nil {
		log.Fatalf("read %s: %v", *ackIn, err)
	}
	if ack.Seq != c.Seq {
		log.Fatalf("revocation is for state %d, current is %d", ack.Seq, c.Seq)
	}
	got, err := hashOfSecret(ack.Preimage)
	if err != nil || got != c.TheirRevHash {
		log.Fatal("revocation preimage does not match the previous state's hash")
	}
	c.TheirRevoked[seqKey(c.Seq)] = ack.Preimage
	promotePending(c)
	if err := writeBiChannel(*in, c); err != nil {
		log.Fatalf("write %s: %v", *in, err)
	}
	fmt.Printf("settled state %d: A %s, B %s\n", c.Seq, core.FormatAmount(c.BalA), core.FormatAmount(c.BalB))
}

func promotePending(c *biChannel) {
	p := c.Pending
	c.RevokedMeta = append(c.RevokedMeta, revokedMeta{
		Seq: c.Seq, Timeout: c.Timeout, TheirHash: c.TheirRevHash,
		TheirBal: c.balOf(c.theirRole(), c.BalA, c.BalB),
	})
	c.Seq, c.BalA, c.BalB, c.Timeout = p.Seq, p.BalA, p.BalB, p.Timeout
	c.MyRevSecret, c.MyRevHash, c.TheirRevHash = p.MyRevSecret, p.MyRevHash, p.TheirRevHash
	c.Close = p.Close
	c.Pending = nil
}

func biClose(args []string) {
	fs := flag.NewFlagSet("channel close", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "channel.json", "the channel")
	keyFile := fs.String("key", "", "your wallet key file")
	_ = fs.Parse(args)
	if *keyFile == "" {
		fmt.Println("usage: dnas channel close -in channel.json -key W.json")
		exitCode(2)
		return
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if c.myAddr() != w.Address() {
		log.Fatal("this key is not a party to the channel")
	}
	if c.Pending != nil {
		log.Fatal("an update is in flight; finish it or the close may not be the latest state both parties can punish")
	}
	if !c.armed() {
		log.Fatal("no close signed by the counterparty")
	}
	if c.Closed != "" {
		log.Fatalf("already closed by %s", short(c.Closed))
	}
	tx := *c.Close
	if err := signChannelTx(&tx, w); err != nil && !isAlreadySigned(err) {
		log.Fatalf("sign: %v", err)
	}
	if len(tx.Signatures) < 2 {
		log.Fatalf("the close carries %d of the 2 signatures it needs", len(tx.Signatures))
	}
	base := ensureHTTP(*apiAddr)
	if err := postJSON(base+"/tx", tx); err != nil {
		log.Fatalf("rejected: %v", err)
	}
	c.Closed = tx.Hash()
	if err := writeBiChannel(*in, c); err != nil {
		log.Fatalf("write %s: %v", *in, err)
	}
	fmt.Printf("force-closed state %d (tx %s)\n", c.Seq, short(c.Closed))
	if c.Relative {
		fmt.Printf("your delayed output unlocks %d blocks after this close confirms; run `dnas channel watch` until then\n", c.Delay)
	} else {
		fmt.Printf("your delayed output unlocks at height %d; run `dnas channel watch` until then\n", c.Timeout)
	}
}

func biWatch(args []string) {
	fs := flag.NewFlagSet("channel watch", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "channel.json", "the channel")
	keyFile := fs.String("key", "", "your wallet key file")
	once := fs.Bool("once", false, "one pass, then exit")
	_ = fs.Parse(args)
	if *keyFile == "" {
		fmt.Println("usage: dnas channel watch -in channel.json -key W.json [-once]")
		exitCode(2)
		return
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	base := ensureHTTP(*apiAddr)
	for {
		c, err := readBiChannel(*in)
		if err != nil {
			log.Fatalf("read %s: %v", *in, err)
		}
		acted, err := biWatchOnce(base, w, c, *in)
		if err != nil {
			log.Printf("watch: %v", err)
		} else if acted != "" {
			fmt.Println(acted)
		}
		if *once {
			return
		}
		time.Sleep(2 * time.Second)
	}
}

func biWatchOnce(base string, w *wallet.Wallet, c *biChannel, path string) (string, error) {
	height, err := tipHeight(base)
	if err != nil {
		return "", err
	}
	chAcc, err := fetchAccount(base, c.Address)
	if err != nil {
		return "", err
	}
	if chAcc.Nonce == 0 {
		if !c.Relative && c.Pending == nil && height+c.Delay/2 >= c.Timeout {
			return fmt.Sprintf("timeout height %d is approaching (chain %d); refresh with `dnas channel pay -refresh`", c.Timeout, height), nil
		}
		return "", nil
	}
	// Channel spent: punish any revoked state whose HTLC is still funded, then
	// claim our delayed output of the current state once the timeout has passed.
	var notes []string
	if err := biPunishKnown(base, w, c, &notes); err != nil {
		return "", err
	}
	if err := biSweepCurrent(base, w, c, height, &notes); err != nil {
		return "", err
	}
	if c.Closed == "" {
		c.Closed = "seen"
		_ = writeBiChannel(path, c)
	}
	if len(notes) == 0 {
		return "", nil
	}
	out := notes[0]
	for _, n := range notes[1:] {
		out += "; " + n
	}
	return out, nil
}

func biSweepCurrent(base string, w *wallet.Wallet, c *biChannel, height uint64, notes *[]string) error {
	addr, _, _, err := c.htlcOf(c.myAddr(), c.Timeout, c.MyRevHash)
	if err != nil {
		return err
	}
	acc, err := fetchAccount(base, addr)
	if err != nil || acc.Balance <= c.Fee || acc.Nonce != 0 {
		return nil
	}
	if c.Relative {
		if acc.CreditHeight == 0 || height < acc.CreditHeight+c.Delay {
			return nil
		}
	} else if height < c.Timeout {
		return nil
	}
	if err := submitHTLCRefund(base, w, addr, c.MyRevHash, c.theirPub(), c.Timeout, c.htlcDelay(), c.myAddr(), c.Fee, acc); err != nil {
		return err
	}
	*notes = append(*notes, "claimed delayed output "+core.FormatAmount(acc.Balance-c.Fee))
	return nil
}

func biPunishKnown(base string, w *wallet.Wallet, c *biChannel, notes *[]string) error {
	if c.RevokedMeta == nil {
		return nil
	}
	for _, meta := range c.RevokedMeta {
		pre, ok := c.theirSecret(meta.Seq)
		if !ok {
			continue
		}
		addr, _, _, err := c.htlcOf(c.theirAddr(), meta.Timeout, meta.TheirHash)
		if err != nil {
			return err
		}
		acc, err := fetchAccount(base, addr)
		if err != nil || acc.Balance <= c.Fee || acc.Nonce != 0 {
			continue
		}
		if err := submitHTLCClaim(base, w, addr, meta.TheirHash, c.theirPub(), meta.Timeout, c.htlcDelay(), pre, c.myAddr(), c.Fee, acc); err != nil {
			return err
		}
		*notes = append(*notes, fmt.Sprintf("punished revoked state %d", meta.Seq))
	}
	return nil
}

func (c *biChannel) htlcDelay() uint64 {
	if c.Relative {
		return c.Delay
	}
	return 0
}

func submitHTLCClaim(base string, w *wallet.Wallet, addr, hash, senderPub string, timeout, delay uint64, preimage, to string, fee uint64, acc account) error {
	script, err := htlcScriptFromHex(hash, w.PublicKeyHex(), senderPub, timeout, delay)
	if err != nil {
		return err
	}
	raw, err := hex.DecodeString(preimage)
	if err != nil {
		return err
	}
	tx := core.Transaction{
		From: addr, To: to, Amount: acc.Balance - fee, Fee: fee, Nonce: acc.Nonce, HTLC: script,
	}
	tx.SignHTLCClaim(w, raw)
	return postJSON(base+"/tx", tx)
}

func submitHTLCRefund(base string, w *wallet.Wallet, addr, hash, recipientPub string, timeout, delay uint64, to string, fee uint64, acc account) error {
	script, err := htlcScriptFromHex(hash, recipientPub, w.PublicKeyHex(), timeout, delay)
	if err != nil {
		return err
	}
	tx := core.Transaction{
		From: addr, To: to, Amount: acc.Balance - fee, Fee: fee, Nonce: acc.Nonce, HTLC: script,
	}
	tx.SignHTLCRefund(w)
	return postJSON(base+"/tx", tx)
}

func biStatus(args []string) {
	fs := flag.NewFlagSet("channel status", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "channel.json", "the channel")
	_ = fs.Parse(args)
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	fmt.Printf("channel   %s (bidirectional, %s, %s)\n", c.Address, c.Role, c.Network)
	fmt.Printf("A %s  bal %s\n", c.PartyA, core.FormatAmount(c.BalA))
	fmt.Printf("B %s  bal %s\n", c.PartyB, core.FormatAmount(c.BalB))
	if c.Relative {
		fmt.Printf("seq       %d  delay %d (relative)\n", c.Seq, c.Delay)
	} else {
		fmt.Printf("seq       %d  timeout %d  delay %d\n", c.Seq, c.Timeout, c.Delay)
	}
	fmt.Printf("armed     %v\n", c.armed())
	fmt.Printf("funded    A %s  B %s\n", dashIfEmpty(short(c.FundedA)), dashIfEmpty(short(c.FundedB)))
	fmt.Printf("closed    %s\n", dashIfEmpty(short(c.Closed)))
	if c.Pending != nil {
		fmt.Printf("pending   state %d\n", c.Pending.Seq)
	}
	if base := ensureHTTP(*apiAddr); true {
		if height, err := tipHeight(base); err == nil {
			fmt.Printf("chain     height %d\n", height)
		}
	}
}

func requireCSV(base string) error {
	var info struct {
		Height   uint64            `json:"height"`
		Upgrades map[string]uint64 `json:"upgrades"`
	}
	if err := getJSON(base+"/info", &info); err != nil {
		return fmt.Errorf("ask the node whether csv is active: %w", err)
	}
	h, ok := info.Upgrades[core.UpgradeCSV]
	if !ok || info.Height+1 < h {
		return fmt.Errorf("relative delays need the csv upgrade (schedule -upgrades csv:HEIGHT)")
	}
	return nil
}

type biSettleOffer struct {
	Seq  uint64           `json:"seq"`
	BalA uint64           `json:"bal_a"`
	BalB uint64           `json:"bal_b"`
	Tx   core.Transaction `json:"tx"`
}

// biSettle proposes a cooperative close, or completes one the counterparty
// proposed. Both signatures are required, and the spend pays both balances
// directly with no delay.
func biSettle(args []string) {
	fs := flag.NewFlagSet("channel settle", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "channel.json", "the channel")
	keyFile := fs.String("key", "", "your wallet key file")
	out := fs.String("o", "channel-settle.json", "where to write the proposed settle")
	accept := fs.String("accept", "", "a settle the counterparty proposed")
	_ = fs.Parse(args)
	if *keyFile == "" {
		fmt.Println("usage: dnas channel settle -in channel.json -key W.json [-o channel-settle.json | -accept channel-settle.json]")
		exitCode(2)
		return
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if c.myAddr() != w.Address() {
		log.Fatal("this key is not a party to the channel")
	}
	if c.Pending != nil {
		log.Fatal("an update is in flight; finish it before a cooperative close")
	}
	if c.Closed != "" {
		log.Fatalf("already closed by %s", short(c.Closed))
	}
	want, err := c.buildSettle()
	if err != nil {
		log.Fatalf("settle: %v", err)
	}
	if *accept == "" {
		if err := signChannelTx(&want, w); err != nil {
			log.Fatalf("sign: %v", err)
		}
		offer := biSettleOffer{Seq: c.Seq, BalA: c.BalA, BalB: c.BalB, Tx: want}
		if err := writeJSONFile(*out, offer); err != nil {
			log.Fatalf("write %s: %v", *out, err)
		}
		fmt.Printf("proposed cooperative close of state %d: A %s, B %s\n",
			c.Seq, core.FormatAmount(c.BalA), core.FormatAmount(c.BalB))
		fmt.Printf("wrote %s — send it to the counterparty; they run `dnas channel settle -accept`\n", *out)
		return
	}
	var offer biSettleOffer
	if err := readJSONFile(*accept, &offer); err != nil {
		log.Fatalf("read %s: %v", *accept, err)
	}
	if offer.Seq != c.Seq || offer.BalA != c.BalA || offer.BalB != c.BalB {
		log.Fatal("the settle is not for the balances this channel currently holds")
	}
	if err := sameChannelTx(offer.Tx, want); err != nil {
		log.Fatalf("settle refused: %v", err)
	}
	if !verifyChannelSignature(offer.Tx, c.theirPub()) {
		log.Fatal("the settle does not carry the counterparty's signature")
	}
	tx := offer.Tx
	if err := signChannelTx(&tx, w); err != nil && !isAlreadySigned(err) {
		log.Fatalf("sign: %v", err)
	}
	if len(tx.Signatures) < 2 {
		log.Fatalf("the settle carries %d of the 2 signatures it needs", len(tx.Signatures))
	}
	base := ensureHTTP(*apiAddr)
	if err := postJSON(base+"/tx", tx); err != nil {
		log.Fatalf("rejected: %v", err)
	}
	c.Closed = tx.Hash()
	if err := writeBiChannel(*in, c); err != nil {
		log.Fatalf("write %s: %v", *in, err)
	}
	fmt.Printf("cooperatively closed state %d (tx %s)\n", c.Seq, short(c.Closed))
	fmt.Printf("A receives %s, B receives %s, both immediately\n",
		core.FormatAmount(c.BalA), core.FormatAmount(c.BalB))
}

type towerFile struct {
	Version  int                `json:"version"`
	Network  string             `json:"network"`
	Channel  string             `json:"channel"`
	PayTo    string             `json:"pay_to"`
	Relative bool               `json:"relative,omitempty"`
	Delay    uint64             `json:"delay"`
	Timeout  uint64             `json:"timeout,omitempty"`
	Claims   []core.Transaction `json:"claims,omitempty"`
	Refund   *core.Transaction  `json:"refund,omitempty"`
	RefundTo string             `json:"refund_addr,omitempty"`
}

// biTowerExport signs justice claims (and the current delayed refund) for a
// watchtower. The file holds no spend key: every transaction already pays PayTo.
func biTowerExport(args []string) {
	fs := flag.NewFlagSet("channel tower-export", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "channel.json", "the channel")
	keyFile := fs.String("key", "", "your wallet key file")
	out := fs.String("o", "channel-tower.json", "where to write the watchtower file")
	_ = fs.Parse(args)
	if *keyFile == "" {
		fmt.Println("usage: dnas channel tower-export -in channel.json -key W.json [-api URL] [-o channel-tower.json]")
		exitCode(2)
		return
	}
	w, _, err := openKeyFile(*keyFile)
	if err != nil {
		log.Fatalf("key error: %v", err)
	}
	c, err := readBiChannel(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	if c.myAddr() != w.Address() {
		log.Fatal("this key is not a party to the channel")
	}
	base := ensureHTTP(*apiAddr)
	tw := towerFile{
		Version: 1, Network: core.NetworkName(), Channel: c.Address, PayTo: c.myAddr(),
		Relative: c.Relative, Delay: c.Delay, Timeout: c.Timeout,
	}
	for _, meta := range c.RevokedMeta {
		pre, ok := c.theirSecret(meta.Seq)
		if !ok {
			continue
		}
		addr, _, _, err := c.htlcOf(c.theirAddr(), meta.Timeout, meta.TheirHash)
		if err != nil {
			log.Fatalf("htlc: %v", err)
		}
		amount := meta.TheirBal
		if acc, err := fetchAccount(base, addr); err == nil && acc.Balance > 0 {
			amount = acc.Balance
		}
		if amount <= c.Fee {
			continue
		}
		raw, err := hex.DecodeString(pre)
		if err != nil {
			log.Fatalf("preimage: %v", err)
		}
		script, err := htlcScriptFromHex(meta.TheirHash, w.PublicKeyHex(), c.theirPub(), meta.Timeout, c.htlcDelay())
		if err != nil {
			log.Fatalf("script: %v", err)
		}
		tx := core.Transaction{
			From: addr, To: c.myAddr(), Amount: amount - c.Fee, Fee: c.Fee, Nonce: 0, HTLC: script,
		}
		tx.SignHTLCClaim(w, raw)
		tw.Claims = append(tw.Claims, tx)
	}
	if c.armed() {
		addr, _, _, err := c.htlcOf(c.myAddr(), c.Timeout, c.MyRevHash)
		if err != nil {
			log.Fatalf("htlc: %v", err)
		}
		myBal := c.balOf(c.Role, c.BalA, c.BalB)
		if myBal > c.Fee {
			script, err := htlcScriptFromHex(c.MyRevHash, c.theirPub(), w.PublicKeyHex(), c.Timeout, c.htlcDelay())
			if err != nil {
				log.Fatalf("script: %v", err)
			}
			tx := core.Transaction{
				From: addr, To: c.myAddr(), Amount: myBal - c.Fee, Fee: c.Fee, Nonce: 0, HTLC: script,
			}
			tx.SignHTLCRefund(w)
			tw.Refund = &tx
			tw.RefundTo = addr
		}
	}
	if err := writeJSONFile(*out, tw); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	fmt.Printf("exported %d justice claim(s) for %s to %s\n", len(tw.Claims), short(c.Address), *out)
	fmt.Println("the watchtower needs no spend key; re-export after every settled update")
}

func biTowerWatch(args []string) {
	fs := flag.NewFlagSet("channel tower-watch", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "channel-tower.json", "the watchtower file")
	once := fs.Bool("once", false, "one pass, then exit")
	_ = fs.Parse(args)
	base := ensureHTTP(*apiAddr)
	for {
		acted, err := towerWatchOnce(base, *in)
		if err != nil {
			log.Printf("tower-watch: %v", err)
		} else if acted != "" {
			fmt.Println(acted)
		}
		if *once {
			return
		}
		time.Sleep(2 * time.Second)
	}
}

func towerWatchOnce(base, path string) (string, error) {
	var tw towerFile
	if err := readJSONFile(path, &tw); err != nil {
		return "", err
	}
	if tw.Network != "" && tw.Network != core.NetworkName() {
		if err := core.SetNetwork(tw.Network); err != nil {
			return "", err
		}
	}
	height, err := tipHeight(base)
	if err != nil {
		return "", err
	}
	var notes []string
	for _, tx := range tw.Claims {
		acc, err := fetchAccount(base, tx.From)
		if err != nil || acc.Balance <= tx.Fee || acc.Nonce != 0 {
			continue
		}
		if acc.Balance-tx.Fee != tx.Amount {
			continue
		}
		if err := postJSON(base+"/tx", tx); err != nil {
			return "", err
		}
		notes = append(notes, "broadcast a justice claim")
	}
	if tw.Refund != nil && tw.RefundTo != "" {
		acc, err := fetchAccount(base, tw.RefundTo)
		if err == nil && acc.Balance > tw.Refund.Fee && acc.Nonce == 0 && acc.Balance-tw.Refund.Fee == tw.Refund.Amount {
			ready := false
			if tw.Relative {
				ready = acc.CreditHeight != 0 && height >= acc.CreditHeight+tw.Delay
			} else {
				ready = height >= tw.Timeout
			}
			if ready {
				if err := postJSON(base+"/tx", *tw.Refund); err != nil {
					return "", err
				}
				notes = append(notes, "broadcast the delayed refund")
			}
		}
	}
	if len(notes) == 0 {
		return "", nil
	}
	out := notes[0]
	for _, n := range notes[1:] {
		out += "; " + n
	}
	return out, nil
}

func writeJSONFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return wallet.WriteFileAtomic(path, append(data, '\n'), 0o600)
}

func readJSONFile(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}
