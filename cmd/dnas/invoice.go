package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// Asking to be paid, and finding out whether you were.
//
// Every piece of this existed and none of it was joined up. Someone selling
// something needs three things: a way to state what they want (an address, an
// amount, a reference), a way to hand that to the payer without either of them
// retyping an address, and a way to learn that the payment arrived — verified,
// not "the node I asked said so".
//
//	dnas invoice new   -amount 2.5 -memo "two coffees"   → invoice.json + a dnas: URI
//	dnas invoice pay   -in invoice.json -key mine.json   → pays it, checking the total
//	dnas invoice pay   -uri 'dnas:ADDR?amount=2.5'       → pays a pasted URI
//	dnas invoice watch -in invoice.json                  → waits, then exits 0 when paid
//
// `watch` is the part worth being careful about, because it is the step where
// money is at stake and where a merchant would otherwise trust a node's word. It
// verifies the header chain's proof of work itself, uses compact filters to find
// the blocks that touch the address, downloads and authenticates those bodies
// against their headers, and only then counts what arrived. And it waits for
// confirmations before saying yes: a payment in the mempool, or in the tip block
// alone, can still be reorganized away.
//
// The honest limitation, stated in the file and by the command: an address can
// be paid more than once, so an invoice is matched by (address, amount, and
// payments no older than the invoice). Two invoices for the same amount on the
// same address cannot be told apart — use a fresh address per invoice, which is
// what -key with an HD-derived key file is for.
type invoiceFile struct {
	Version       int    `json:"version"`
	Network       string `json:"network"`
	Address       string `json:"address"`
	Amount        uint64 `json:"amount"`
	Memo          string `json:"memo,omitempty"`
	Reference     string `json:"reference"`   // a local id, so two invoices are distinguishable in YOUR records
	FromHeight    uint64 `json:"from_height"` // payments below this height are not this invoice's
	ExpiresHeight uint64 `json:"expires_height,omitempty"`
	Created       string `json:"created"`
	// Derived records where this invoice's address came from when it was taken
	// from a seed (-seed). Without it the address is a dead end: the merchant
	// can see it was paid and cannot work out which key spends it.
	Derived *invoiceDerivation `json:"derived,omitempty"`
}

// invoiceDerivation is the SLIP-0010 position of a freshly derived address.
type invoiceDerivation struct {
	SeedFile string `json:"seed_file"`
	Account  uint32 `json:"account"`
	Index    uint32 `json:"index"`
}

const invoiceFileVersion = 1

// invoiceConfirmations is how many blocks an invoice waits for before it calls a
// payment settled. One block is not enough: the tip is the block most likely to
// be replaced, and a merchant who ships on one confirmation has been paid with a
// transaction that can still be undone.
const invoiceConfirmations = 3

func runInvoice(args []string) {
	if len(args) == 0 {
		fmt.Println(`usage: dnas invoice <new | show | watch | pay> [flags]
  new   -amount A [-memo TEXT] [-seed S.json | -key W.json | -address ADDR]
        [-expire-in N] [-o FILE]
        write an invoice and print the dnas: URI to hand to the payer.
        -seed derives a FRESH address for each invoice from one backup phrase,
        so two invoices for the same amount are never the same address
  show  -in FILE                       what it asks for, and its URI
  watch -in FILE [-confirmations N] [-wait]
        verify against a PoW chain whether it has been paid; exit 0 when it has
  serve -dir DIR [-webhook URL] [-state FILE] [-every D] [-once]
        watch a whole directory of invoices and call a webhook when one settles;
        remembers what it has reported, so a restart does not lose or repeat it
  pay   -in FILE -key W.json           pay it from a light wallet
  pay   -uri 'dnas:ADDR?amount=2.5' -key W.json
        pay a pasted URI directly, with no invoice file`)
		return
	}
	switch args[0] {
	case "new":
		invoiceNew(args[1:])
	case "show":
		invoiceShow(args[1:])
	case "watch":
		invoiceWatch(args[1:])
	case "serve":
		invoiceServe(args[1:])
	case "pay":
		invoicePay(args[1:])
	default:
		fmt.Println("unknown invoice command:", args[0], "(new | show | watch | pay)")
	}
}

// invoiceURI renders the payment request as a URI, so a payer scans or pastes
// one string instead of retyping an address and an amount. It is deliberately
// the same shape as every other coin's: scheme, address, query parameters.
func invoiceURI(inv invoiceFile) string {
	return core.BuildPaymentURI(inv.Address, inv.Amount, inv.Memo, inv.Reference)
}

// newReference is a short random id for the merchant's own records. It is NOT a
// payment identifier: nothing on the chain carries it unless the payer chooses
// to put it in a memo, and an invoice that depended on the payer doing that
// would be an invoice that mostly does not get matched.
func newReference() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "ref"
	}
	return hex.EncodeToString(b[:])
}

func invoiceNew(args []string) {
	fs := flag.NewFlagSet("invoice new", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	amountStr := fs.String("amount", "", "amount in DNAS (required)")
	memo := fs.String("memo", "", "what the payment is for")
	address := fs.String("address", "", "address to be paid at")
	keyFile := fs.String("key", "", "take the address from this key file instead")
	seedFile := fs.String("seed", "", "derive a FRESH address from this seed file (created if absent); the fix for two invoices being indistinguishable")
	expireIn := fs.Uint64("expire-in", 0, "stop accepting payment this many blocks from now")
	out := fs.String("o", "invoice.json", "file to write")
	_ = fs.Parse(args)

	if *amountStr == "" {
		log.Fatal("invoice new: -amount is required")
	}
	amount, err := core.ParseAmount(*amountStr)
	if err != nil {
		log.Fatalf("bad -amount: %v", err)
	}
	base := ensureHTTP(*apiAddr)
	adoptNetwork(base)

	addr := *address
	var derived *invoiceDerivation
	var seedCreated bool
	switch {
	case *seedFile != "" && (addr != "" || *keyFile != ""):
		log.Fatal("give -seed, -address or -key, not more than one")
	case addr != "" && *keyFile != "":
		log.Fatal("give -address or -key, not both")
	case *seedFile != "":
		// A fresh address per invoice, so two invoices for the same amount are
		// never the same address and cannot be confused for one another.
		a, index, created, err := nextInvoiceAddress(*seedFile, core.NetworkName())
		if err != nil {
			log.Fatalf("seed: %v", err)
		}
		addr, seedCreated = a, created
		derived = &invoiceDerivation{SeedFile: *seedFile, Index: index}
	case *keyFile != "":
		w, _, err := openKeyFile(*keyFile)
		if err != nil {
			log.Fatalf("key: %v", err)
		}
		addr = w.Address()
	case addr == "":
		log.Fatal("invoice new: say where to be paid with -address or -key")
	}
	// Normalized, not just validated: the hex spelling is case-insensitive to
	// the checksum but not to the ledger, so only the canonical form may be used.
	if canonical, err := wallet.NormalizeAddress(addr); err != nil {
		log.Fatalf("invalid address: %v", err)
	} else {
		addr = canonical
	}

	// The height the invoice starts from matters: without it, coin that arrived
	// at this address last week would settle today's invoice.
	height, err := tipHeight(base)
	if err != nil {
		log.Fatalf("ask the node for its height: %v", err)
	}
	inv := invoiceFile{
		Version: invoiceFileVersion, Network: core.NetworkName(), Address: addr,
		Amount: amount, Memo: *memo, Reference: newReference(),
		FromHeight: height + 1, Created: time.Now().UTC().Format(time.RFC3339),
		Derived: derived,
	}
	if *expireIn > 0 {
		inv.ExpiresHeight = height + *expireIn
	}
	if err := writeInvoice(*out, inv); err != nil {
		log.Fatalf("write %s: %v", *out, err)
	}
	fmt.Printf("invoice %s for %s\n", inv.Reference, core.FormatAmount(inv.Amount))
	if inv.Memo != "" {
		fmt.Printf("  for      %q\n", inv.Memo)
	}
	fmt.Printf("  pay to   %s\n", inv.Address)
	fmt.Printf("  from     block %d", inv.FromHeight)
	if inv.ExpiresHeight > 0 {
		fmt.Printf(" until block %d", inv.ExpiresHeight)
	}
	fmt.Printf("\n  uri      %s\n", invoiceURI(inv))
	fmt.Printf("wrote %s. Watch for payment with:\n    dnas invoice watch -in %s -wait\n", *out, *out)
	if derived != nil {
		fmt.Printf("address %d derived from %s — every invoice gets its own, so two for the\n", derived.Index, derived.SeedFile)
		fmt.Println("same amount can never be confused for one another.")
		if seedCreated {
			fmt.Println()
			fmt.Printf("WROTE A NEW SEED to %s (mode 0600). It is the ONLY way to spend what\n", derived.SeedFile)
			fmt.Println("these addresses are paid. Back it up now; it is not printed again.")
		}
		return
	}
	fmt.Println("note: an address can be paid more than once, so two invoices for the same")
	fmt.Println("      amount at the same address cannot be told apart. Use -seed for a fresh")
	fmt.Println("      address per invoice, or a fresh key file per invoice.")
}

func writeInvoice(path string, inv invoiceFile) error {
	data, err := json.MarshalIndent(inv, "", "  ")
	if err != nil {
		return err
	}
	return wallet.WriteFileAtomic(path, append(data, '\n'), 0o600)
}

// readInvoice loads an invoice and switches to its network, so the payer and the
// payee cannot end up checking different chains.
func readInvoice(path string) (invoiceFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return invoiceFile{}, err
	}
	var inv invoiceFile
	if err := json.Unmarshal(data, &inv); err != nil {
		return invoiceFile{}, fmt.Errorf("not an invoice: %w", err)
	}
	if inv.Version != invoiceFileVersion {
		return invoiceFile{}, fmt.Errorf("this invoice is format version %d, and this build understands %d",
			inv.Version, invoiceFileVersion)
	}
	if err := wallet.ValidateAddress(inv.Address); err != nil {
		return invoiceFile{}, fmt.Errorf("this invoice names no valid address: %w", err)
	}
	if inv.Amount == 0 {
		return invoiceFile{}, errors.New("this invoice asks for nothing")
	}
	if inv.Network != core.NetworkName() {
		if err := core.SetNetwork(inv.Network); err != nil {
			return invoiceFile{}, fmt.Errorf("this invoice is for the unknown network %q", inv.Network)
		}
	}
	return inv, nil
}

func invoiceShow(args []string) {
	fs := flag.NewFlagSet("invoice show", flag.ExitOnError)
	in := fs.String("in", "invoice.json", "invoice file")
	_ = fs.Parse(args)
	inv, err := readInvoice(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	fmt.Printf("invoice   %s (%s)\n", inv.Reference, inv.Network)
	fmt.Printf("amount    %s\n", core.FormatAmount(inv.Amount))
	if inv.Memo != "" {
		fmt.Printf("for       %q\n", inv.Memo)
	}
	fmt.Printf("pay to    %s\n", inv.Address)
	fmt.Printf("from      block %d\n", inv.FromHeight)
	if inv.ExpiresHeight > 0 {
		fmt.Printf("expires   block %d\n", inv.ExpiresHeight)
	}
	fmt.Printf("created   %s\n", inv.Created)
	fmt.Printf("uri       %s\n", invoiceURI(inv))
}

// invoicePayment is what a scan of the chain found for an invoice.
type invoicePayment struct {
	Received      uint64 // total paid to the address at or above the invoice's height
	Settled       uint64 // of that, the part with enough confirmations
	Confirmations uint64 // of the shallowest payment counted
	Blocks        []uint64
	Expired       bool
}

// matchInvoice counts what an invoice has been paid, from authenticated blocks.
// Pure, so the matching rules are unit-tested without a node.
//
// The rules, and why each one is there:
//
//   - only payments TO the invoice's address count, and a multi-recipient
//     transaction is counted per recipient (a payer batching several invoices
//     into one transaction is paying each of them);
//   - only payments at or above the invoice's starting height count, or old coin
//     sitting at a reused address would settle every new invoice;
//   - a payment shallower than `confirmations` is counted as received but not as
//     settled, because it can still be reorganized away;
//   - a payment after the expiry height does not count at all: the invoice said
//     when it stopped being an offer.
func matchInvoice(inv invoiceFile, blocks []core.Block, tipHeight uint64, confirmations uint64) invoicePayment {
	var p invoicePayment
	p.Confirmations = ^uint64(0)
	for _, b := range blocks {
		if b.Index < inv.FromHeight {
			continue
		}
		if inv.ExpiresHeight > 0 && b.Index > inv.ExpiresHeight {
			p.Expired = true
			continue
		}
		confs := uint64(0)
		if tipHeight >= b.Index {
			confs = tipHeight - b.Index + 1
		}
		for _, tx := range b.Transactions {
			if tx.IsCoinbase() {
				continue // a block reward is not somebody paying an invoice
			}
			for _, o := range txOutputs(tx) {
				if o.To != inv.Address {
					continue
				}
				p.Received += o.Amount
				if confs >= confirmations {
					p.Settled += o.Amount
					if confs < p.Confirmations {
						p.Confirmations = confs
					}
				}
				p.Blocks = append(p.Blocks, b.Index)
			}
		}
	}
	if p.Confirmations == ^uint64(0) {
		p.Confirmations = 0
	}
	// An invoice is expired only if it can no longer BE paid, not merely because
	// some late payment was seen: one that was already settled in time stands.
	if inv.ExpiresHeight > 0 && tipHeight > inv.ExpiresHeight && p.Settled < inv.Amount {
		p.Expired = true
	} else if p.Settled >= inv.Amount {
		p.Expired = false
	}
	return p
}

// scanInvoice fetches and authenticates the blocks touching an invoice's
// address, then matches them. Every step is verified against a proof-of-work
// header chain the client checks itself — this is the step where money is at
// stake, and "the node says so" is not an answer.
func scanInvoice(base string, inv invoiceFile, confirmations uint64) (invoicePayment, uint64, error) {
	headers, filters, err := verifiedFilters(base)
	if err != nil {
		return invoicePayment{}, 0, err
	}
	tip := headers[len(headers)-1].Index
	var matched []core.Block
	for _, f := range filters {
		if f.Index < inv.FromHeight || !f.Match(inv.Address) {
			continue
		}
		b, err := spvFetchBlock(base, headers[f.Index])
		if err != nil {
			return invoicePayment{}, tip, fmt.Errorf("fetch block %d: %w", f.Index, err)
		}
		matched = append(matched, b)
	}
	return matchInvoice(inv, matched, tip, confirmations), tip, nil
}

func invoiceWatch(args []string) {
	fs := flag.NewFlagSet("invoice watch", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "invoice.json", "invoice file")
	confirmations := fs.Uint64("confirmations", invoiceConfirmations, "blocks required before a payment is settled")
	wait := fs.Bool("wait", false, "keep checking until it is paid or expires")
	every := fs.Duration("every", 10*time.Second, "with -wait, how often to re-check")
	_ = fs.Parse(args)

	inv, err := readInvoice(*in)
	if err != nil {
		log.Fatalf("read %s: %v", *in, err)
	}
	base := ensureHTTP(*apiAddr)
	adoptNetwork(base)
	if inv.Network != core.NetworkName() {
		log.Fatalf("this invoice is for %s and the node is on %s", inv.Network, core.NetworkName())
	}

	for {
		p, tip, err := scanInvoice(base, inv, *confirmations)
		if err != nil {
			log.Fatalf("verify against the chain: %v", err)
		}
		switch {
		case p.Settled >= inv.Amount:
			fmt.Printf("✓ PAID: %s settled (%s asked) with %d confirmation(s), blocks %v\n",
				core.FormatAmount(p.Settled), core.FormatAmount(inv.Amount), p.Confirmations, p.Blocks)
			if p.Settled > inv.Amount {
				fmt.Printf("  overpaid by %s\n", core.FormatAmount(p.Settled-inv.Amount))
			}
			fmt.Printf("  verified against a proof-of-work chain to height %d\n", tip)
			return
		case p.Expired:
			fmt.Printf("EXPIRED at block %d: %s of %s settled\n",
				inv.ExpiresHeight, core.FormatAmount(p.Settled), core.FormatAmount(inv.Amount))
			os.Exit(1)
		case p.Received > p.Settled:
			fmt.Printf("waiting: %s received but not yet %d-deep (%s settled of %s asked, height %d)\n",
				core.FormatAmount(p.Received), *confirmations,
				core.FormatAmount(p.Settled), core.FormatAmount(inv.Amount), tip)
		case p.Received > 0:
			fmt.Printf("part-paid: %s of %s (height %d)\n",
				core.FormatAmount(p.Received), core.FormatAmount(inv.Amount), tip)
		default:
			fmt.Printf("unpaid: nothing received at %s since block %d (height %d)\n",
				short(inv.Address), inv.FromHeight, tip)
		}
		if !*wait {
			os.Exit(1)
		}
		time.Sleep(*every)
	}
}

func invoicePay(args []string) {
	fs := flag.NewFlagSet("invoice pay", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	in := fs.String("in", "invoice.json", "invoice file")
	uriArg := fs.String("uri", "", "pay a pasted dnas: payment URI instead of an invoice file")
	keyFile := fs.String("key", "wallet.json", "key file to pay from")
	stateFile := fs.String("f", "spvwallet.json", "light wallet state file")
	yes := fs.Bool("y", false, "do not ask for confirmation")
	feeArg := fs.String("fee", "", "fee in DNAS (default: the node's estimate, capped)")
	_ = fs.Parse(args)

	// A URI may be given with -uri or as a bare argument, because a payer who
	// pastes one will try both. It is the same request an invoice file carries,
	// minus the payee's own bookkeeping, so it takes the same path from here.
	uriText := strings.TrimSpace(*uriArg)
	if uriText == "" && fs.NArg() > 0 && core.IsPaymentURI(fs.Arg(0)) {
		uriText = fs.Arg(0)
	}

	var inv invoiceFile
	if uriText != "" {
		uri, err := core.ParsePaymentURI(uriText)
		if err != nil {
			log.Fatalf("payment URI: %v", err)
		}
		if uri.Amount == 0 {
			log.Fatal("this URI names no amount, so there is nothing to pay; " +
				"use `dnas spv wallet send <address> <amount>` instead")
		}
		// A pasted URI says nothing about which network it is for, unlike an
		// invoice file. The node's network is adopted below and the address
		// checksum has already been checked, which is as far as the URI lets us go.
		inv = invoiceFile{Address: uri.Address, Amount: uri.Amount, Memo: uri.Memo, Reference: uri.Reference}
	} else {
		var err error
		if inv, err = readInvoice(*in); err != nil {
			log.Fatalf("read %s: %v", *in, err)
		}
	}
	base := ensureHTTP(*apiAddr)
	adoptNetwork(base)
	// A URI carries no network (the format has no field for one), so there is
	// nothing to compare and the node's network stands. An invoice FILE does
	// carry one, and a mismatch there is a real error: the payment would be
	// signed for a chain the payee is not watching.
	if inv.Network != "" && inv.Network != core.NetworkName() {
		log.Fatalf("this invoice is for %s and the node is on %s", inv.Network, core.NetworkName())
	}
	// An expired invoice is not a payment request any more, and paying one sends
	// coin the payee has stopped watching for.
	if inv.ExpiresHeight > 0 {
		if height, err := tipHeight(base); err == nil && height > inv.ExpiresHeight {
			log.Fatalf("this invoice expired at block %d and the chain is at %d", inv.ExpiresHeight, height)
		}
	}

	// The fee is settled BEFORE the prompt and passed through explicitly, so the
	// number the payer agrees to is the number that is signed. It used to be
	// estimated after the "send it?" answer, from the node's word, unseen.
	var fee uint64
	if *feeArg != "" {
		f, err := core.ParseAmount(*feeArg)
		if err != nil {
			log.Fatalf("bad -fee: %v", err)
		}
		fee = f
	} else {
		f, err := resolveFee(base, nil)
		if err != nil {
			log.Fatal(err)
		}
		fee = f
	}
	fmt.Printf("paying %s to %s\n", core.FormatAmount(inv.Amount), inv.Address)
	fmt.Printf("  fee %s, total %s\n", core.FormatAmount(fee), core.FormatAmount(inv.Amount+fee))
	if inv.Memo != "" {
		fmt.Printf("  for %q\n", inv.Memo)
	}
	if !*yes {
		fmt.Print("send it? [y/N] ")
		answer, err := readLine()
		if err != nil {
			log.Fatal(err)
		}
		if !strings.EqualFold(strings.TrimSpace(answer), "y") {
			fmt.Println("not sent")
			return
		}
	}
	// The payment goes through the light wallet, so it is signed locally and the
	// nonce and balance come from a state proof rather than the node's word.
	sw, err := loadSPVWallet(*stateFile)
	if err != nil {
		log.Fatalf("wallet state: %v", err)
	}
	amount := strings.TrimSuffix(core.FormatAmount(inv.Amount), " "+core.Ticker)
	feeText := strings.TrimSuffix(core.FormatAmount(fee), " "+core.Ticker)
	sw.send(base, *keyFile, "", []string{inv.Address, amount, feeText},
		sendOptions{Memo: inv.Memo}, func() {
			if err := sw.save(*stateFile); err != nil {
				log.Printf("could not save %s: %v", *stateFile, err)
			}
		})
}
