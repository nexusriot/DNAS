package main

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math/big"
	"os"
	"strings"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// Stealth addresses, confidential amounts, and FROST threshold signing.
// These are CLI operations: the node verifies what consensus can see, and the
// openings and shares stay with the holder.

func runStealth(args []string) {
	if len(args) == 0 {
		fmt.Println("usage: dnas stealth new|pay|scan|spend ...")
		return
	}
	switch args[0] {
	case "new":
		runStealthNew(args[1:])
	case "pay":
		runStealthPay(args[1:])
	case "scan":
		runStealthScan(args[1:])
	case "spend":
		runStealthSpend(args[1:])
	default:
		fmt.Println("usage: dnas stealth new|pay|scan|spend ...")
	}
}

type stealthFile struct {
	ScanPriv  string `json:"scan_priv"`
	SpendSeed string `json:"spend_seed"`
	Meta      string `json:"meta"`
}

func runStealthNew(args []string) {
	fs := flag.NewFlagSet("stealth new", flag.ExitOnError)
	out := fs.String("o", "stealth.json", "where to write the stealth keys")
	_ = fs.Parse(args)
	keys, err := wallet.NewStealthKeys()
	if err != nil {
		fmt.Println(err)
		return
	}
	// The spend wallet seed is not exported; persist the meta and re-derive
	// from files the scan path needs. Store scan private key and the spend
	// key file beside the meta by writing the wallet seed via Save is not
	// available, so keep the spend key in a sibling wallet file.
	spendPath := *out + ".spend"
	if err := keys.Spend.Save(spendPath); err != nil {
		fmt.Println(err)
		return
	}
	rec := stealthFile{ScanPriv: hex.EncodeToString(keys.Scan.Bytes()), Meta: wallet.EncodeMeta(keys.Meta())}
	data, _ := json.MarshalIndent(rec, "", "  ")
	if err := os.WriteFile(*out, append(data, '\n'), 0o600); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(rec.Meta)
	fmt.Printf("keys written to %s (spend key %s)\n", *out, spendPath)
}

func loadStealth(path string) (*wallet.StealthKeys, stealthFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, stealthFile{}, err
	}
	var rec stealthFile
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, rec, err
	}
	raw, err := hex.DecodeString(rec.ScanPriv)
	if err != nil {
		return nil, rec, err
	}
	scan, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return nil, rec, err
	}
	spend, err := loadWallet(path + ".spend")
	if err != nil {
		return nil, rec, err
	}
	return &wallet.StealthKeys{Scan: scan, Spend: spend}, rec, nil
}

func runStealthPay(args []string) {
	fs := flag.NewFlagSet("stealth pay", flag.ExitOnError)
	api := fs.String("api", "localhost:8080", "node HTTP API")
	key := fs.String("key", "wallet.json", "sender key file")
	meta := fs.String("meta", "", "recipient stealth meta-address")
	fee := fs.Uint64("fee", 1000000, "fee in base units")
	_ = fs.Parse(args)
	if *meta == "" || fs.NArg() < 1 {
		fmt.Println("usage: dnas stealth pay -meta ADDR -key FILE <amount>")
		return
	}
	amount, err := core.ParseAmount(fs.Arg(0))
	if err != nil {
		fmt.Println(err)
		return
	}
	parsed, err := wallet.ParseMeta(*meta)
	if err != nil {
		fmt.Println(err)
		return
	}
	w, err := loadWallet(*key)
	if err != nil {
		fmt.Println(err)
		return
	}
	addr, eph, _, err := wallet.PayStealth(parsed)
	if err != nil {
		fmt.Println(err)
		return
	}
	base := apiBase(*api)
	acc, err := fetchAccount(base, w.Address())
	if err != nil {
		fmt.Println(err)
		return
	}
	tx := core.Transaction{From: w.Address(), To: addr, Amount: amount, Fee: *fee, Nonce: acc.Nonce, Stealth: eph}
	if err := tx.Sign(w); err != nil {
		fmt.Println(err)
		return
	}
	if err := postJSON(base+"/tx", tx); err != nil {
		fmt.Println("rejected:", err)
		return
	}
	fmt.Printf("paid %s to one-time address %s\n", core.FormatAmount(amount), addr)
}

func runStealthScan(args []string) {
	fs := flag.NewFlagSet("stealth scan", flag.ExitOnError)
	api := fs.String("api", "localhost:8080", "node HTTP API")
	keysPath := fs.String("keys", "stealth.json", "stealth key file")
	_ = fs.Parse(args)
	keys, _, err := loadStealth(*keysPath)
	if err != nil {
		fmt.Println(err)
		return
	}
	found, err := scanStealth(apiBase(*api), keys)
	if err != nil {
		fmt.Println(err)
		return
	}
	if len(found) == 0 {
		fmt.Println("no stealth payments found")
		return
	}
	for _, p := range found {
		fmt.Printf("%s  %s  height %d\n", p.addr, core.FormatAmount(p.amount), p.height)
	}
}

type stealthHit struct {
	addr   string
	amount uint64
	height uint64
	eph    []byte
	scalar *big.Int
	pub    []byte
}

func scanStealth(base string, keys *wallet.StealthKeys) ([]stealthHit, error) {
	var hits []stealthHit
	for from := uint64(0); ; from += 100 {
		var blocks []core.Block
		if err := getJSON(fmt.Sprintf("%s/chain?from=%d&limit=100", base, from), &blocks); err != nil {
			return nil, err
		}
		if len(blocks) == 0 {
			break
		}
		for _, b := range blocks {
			for _, tx := range b.Transactions {
				if len(tx.Stealth) != 32 {
					continue
				}
				scalar, pub, _, ok := keys.ScanStealth(tx.Stealth, tx.To)
				if !ok {
					continue
				}
				hits = append(hits, stealthHit{addr: tx.To, amount: tx.Amount, height: b.Index, eph: tx.Stealth, scalar: scalar, pub: pub})
			}
		}
		if len(blocks) < 100 {
			break
		}
	}
	return hits, nil
}

func runStealthSpend(args []string) {
	fs := flag.NewFlagSet("stealth spend", flag.ExitOnError)
	api := fs.String("api", "localhost:8080", "node HTTP API")
	keysPath := fs.String("keys", "stealth.json", "stealth key file")
	fee := fs.Uint64("fee", 1000000, "fee in base units")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Println("usage: dnas stealth spend -keys FILE <to>")
		return
	}
	keys, _, err := loadStealth(*keysPath)
	if err != nil {
		fmt.Println(err)
		return
	}
	base := apiBase(*api)
	hits, err := scanStealth(base, keys)
	if err != nil {
		fmt.Println(err)
		return
	}
	to := fs.Arg(0)
	spent := 0
	for _, h := range hits {
		acc, err := fetchAccount(base, h.addr)
		if err != nil || acc.Balance <= *fee {
			continue
		}
		tx := core.Transaction{From: h.addr, To: to, Amount: acc.Balance - *fee, Fee: *fee, Nonce: acc.Nonce}
		tx.PubKey = h.pub
		tx.Signature = wallet.SignScalar(h.scalar, h.pub, tx.SigningMessage(), nil)
		if err := postJSON(base+"/tx", tx); err != nil {
			fmt.Println("rejected:", err)
			continue
		}
		fmt.Printf("spent %s from %s\n", core.FormatAmount(tx.Amount), h.addr)
		spent++
	}
	if spent == 0 {
		fmt.Println("nothing spendable")
	}
}

func runConfidential(args []string) {
	if len(args) == 0 {
		fmt.Println("usage: dnas confidential shield|send|unshield|balance ...")
		return
	}
	switch args[0] {
	case "shield":
		runConfShield(args[1:])
	case "send":
		runConfSend(args[1:])
	case "unshield":
		runConfUnshield(args[1:])
	case "balance":
		runConfBalance(args[1:])
	default:
		fmt.Println("usage: dnas confidential shield|send|unshield|balance ...")
	}
}

type openingFile map[string]openingRec

type openingRec struct {
	Value uint64 `json:"value"`
	Blind string `json:"blind"`
}

func loadOpenings(path string) openingFile {
	data, err := os.ReadFile(path)
	if err != nil {
		return openingFile{}
	}
	var f openingFile
	if json.Unmarshal(data, &f) != nil {
		return openingFile{}
	}
	return f
}

func saveOpenings(path string, f openingFile) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

func (f openingFile) get(addr string) (wallet.Opening, bool) {
	rec, ok := f[addr]
	if !ok {
		return wallet.Opening{}, false
	}
	blind, err := hex.DecodeString(rec.Blind)
	if err != nil {
		return wallet.Opening{}, false
	}
	return wallet.Opening{Value: rec.Value, Blind: blind}, true
}

func (f openingFile) put(addr string, o wallet.Opening) {
	f[addr] = openingRec{Value: o.Value, Blind: hex.EncodeToString(o.Blind)}
}

func runConfShield(args []string) {
	fs := flag.NewFlagSet("confidential shield", flag.ExitOnError)
	api := fs.String("api", "localhost:8080", "node HTTP API")
	key := fs.String("key", "wallet.json", "key file")
	openings := fs.String("openings", "confidential.json", "opening file")
	fee := fs.Uint64("fee", 1000000, "fee")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Println("usage: dnas confidential shield -key FILE <amount>")
		return
	}
	amount, err := core.ParseAmount(fs.Arg(0))
	if err != nil {
		fmt.Println(err)
		return
	}
	w, err := loadWallet(*key)
	if err != nil {
		fmt.Println(err)
		return
	}
	blind, err := wallet.NewBlind()
	if err != nil {
		fmt.Println(err)
		return
	}
	delta := wallet.Opening{Value: amount, Blind: blind}
	commit, err := wallet.Commit(delta)
	if err != nil {
		fmt.Println(err)
		return
	}
	rp, err := wallet.ProveRange(delta)
	if err != nil {
		fmt.Println(err)
		return
	}
	op, err := wallet.ProveOpen(delta)
	if err != nil {
		fmt.Println(err)
		return
	}
	base := apiBase(*api)
	acc, err := fetchAccount(base, w.Address())
	if err != nil {
		fmt.Println(err)
		return
	}
	tx := core.Transaction{From: w.Address(), Amount: amount, Fee: *fee, Nonce: acc.Nonce,
		Confidential: &core.ConfidentialOp{Kind: core.ConfShield, Commit: commit, Proof: append(rp, op...)}}
	if err := tx.Sign(w); err != nil {
		fmt.Println(err)
		return
	}
	if err := postJSON(base+"/tx", tx); err != nil {
		fmt.Println("rejected:", err)
		return
	}
	book := loadOpenings(*openings)
	cur, ok := book.get(w.Address())
	if ok {
		cur = wallet.Opening{Value: cur.Value + amount, Blind: wallet.AddBlind(cur.Blind, blind)}
	} else {
		cur = delta
	}
	book.put(w.Address(), cur)
	if err := saveOpenings(*openings, book); err != nil {
		fmt.Println("shield submitted, but openings were not saved:", err)
		return
	}
	fmt.Printf("shielded %s\n", core.FormatAmount(amount))
}

func runConfSend(args []string) {
	fs := flag.NewFlagSet("confidential send", flag.ExitOnError)
	api := fs.String("api", "localhost:8080", "node HTTP API")
	key := fs.String("key", "wallet.json", "key file")
	openings := fs.String("openings", "confidential.json", "opening file")
	toPub := fs.String("topub", "", "recipient ed25519 public key hex")
	fee := fs.Uint64("fee", 1000000, "fee")
	_ = fs.Parse(args)
	if fs.NArg() < 2 || *toPub == "" {
		fmt.Println("usage: dnas confidential send -key FILE -topub HEX <to> <amount>")
		return
	}
	to := fs.Arg(0)
	amount, err := core.ParseAmount(fs.Arg(1))
	if err != nil {
		fmt.Println(err)
		return
	}
	w, err := loadWallet(*key)
	if err != nil {
		fmt.Println(err)
		return
	}
	book := loadOpenings(*openings)
	cur, ok := book.get(w.Address())
	if !ok || cur.Value < amount {
		fmt.Println("no confidential balance for that amount; shield first")
		return
	}
	pub, err := hex.DecodeString(*toPub)
	if err != nil {
		fmt.Println(err)
		return
	}
	payBlind, err := wallet.NewBlind()
	if err != nil {
		fmt.Println(err)
		return
	}
	pay := wallet.Opening{Value: amount, Blind: payBlind}
	change := wallet.Opening{Value: cur.Value - amount, Blind: wallet.SubBlind(cur.Blind, payBlind)}
	payCommit, _ := wallet.Commit(pay)
	changeCommit, _ := wallet.Commit(change)
	payRange, err := wallet.ProveRange(pay)
	if err != nil {
		fmt.Println(err)
		return
	}
	changeRange, err := wallet.ProveRange(change)
	if err != nil {
		fmt.Println(err)
		return
	}
	mont, err := wallet.X25519FromEd25519Pub(pub)
	if err != nil {
		fmt.Println(err)
		return
	}
	cipherBlob, err := sealTo(mont, pay)
	if err != nil {
		fmt.Println(err)
		return
	}
	base := apiBase(*api)
	acc, err := fetchAccount(base, w.Address())
	if err != nil {
		fmt.Println(err)
		return
	}
	tx := core.Transaction{From: w.Address(), To: to, Fee: *fee, Nonce: acc.Nonce,
		Confidential: &core.ConfidentialOp{
			Kind: core.ConfTransfer, Commit: payCommit, Change: changeCommit,
			Proof: append(payRange, changeRange...), Cipher: cipherBlob, ToPub: pub,
		}}
	if err := tx.Sign(w); err != nil {
		fmt.Println(err)
		return
	}
	if err := postJSON(base+"/tx", tx); err != nil {
		fmt.Println("rejected:", err)
		return
	}
	book.put(w.Address(), change)
	_ = saveOpenings(*openings, book)
	fmt.Printf("sent confidential %s to %s\n", core.FormatAmount(amount), to)
	fmt.Printf("recipient opening (give this to them if they cannot decrypt): value %d blind %s\n", pay.Value, hex.EncodeToString(pay.Blind))
}

func runConfUnshield(args []string) {
	fs := flag.NewFlagSet("confidential unshield", flag.ExitOnError)
	api := fs.String("api", "localhost:8080", "node HTTP API")
	key := fs.String("key", "wallet.json", "key file")
	openings := fs.String("openings", "confidential.json", "opening file")
	fee := fs.Uint64("fee", 1000000, "fee")
	_ = fs.Parse(args)
	w, err := loadWallet(*key)
	if err != nil {
		fmt.Println(err)
		return
	}
	book := loadOpenings(*openings)
	cur, ok := book.get(w.Address())
	if !ok || cur.Value == 0 {
		fmt.Println("no confidential balance")
		return
	}
	amount := cur.Value
	if fs.NArg() > 0 {
		amount, err = core.ParseAmount(fs.Arg(0))
		if err != nil {
			fmt.Println(err)
			return
		}
	}
	if amount == 0 || amount > cur.Value {
		fmt.Println("bad unshield amount")
		return
	}
	change := wallet.Opening{Value: cur.Value - amount, Blind: cur.Blind}
	if change.Value == 0 {
		change.Blind = make([]byte, 32)
	} else {
		// Keep the same blinding on the remainder only if the opened part uses a
		// fresh blinding whose difference we record. Simpler: open `amount` with a
		// fresh blinding and set change blinding to cur-fresh.
		fresh, err := wallet.NewBlind()
		if err != nil {
			fmt.Println(err)
			return
		}
		change.Blind = wallet.SubBlind(cur.Blind, fresh)
		opened := wallet.Opening{Value: amount, Blind: fresh}
		if err := submitUnshield(apiBase(*api), w, *fee, opened, change); err != nil {
			fmt.Println(err)
			return
		}
		book.put(w.Address(), change)
		_ = saveOpenings(*openings, book)
		fmt.Printf("unshielded %s\n", core.FormatAmount(amount))
		return
	}
	opened := wallet.Opening{Value: amount, Blind: cur.Blind}
	if err := submitUnshield(apiBase(*api), w, *fee, opened, change); err != nil {
		fmt.Println(err)
		return
	}
	delete(book, w.Address())
	_ = saveOpenings(*openings, book)
	fmt.Printf("unshielded %s\n", core.FormatAmount(amount))
}

func submitUnshield(base string, w *wallet.Wallet, fee uint64, opened, change wallet.Opening) error {
	changeCommit, err := wallet.Commit(change)
	if err != nil {
		return err
	}
	commit, err := wallet.Commit(opened)
	if err != nil {
		return err
	}
	rp, err := wallet.ProveRange(change)
	if err != nil {
		return err
	}
	op, err := wallet.ProveOpen(opened)
	if err != nil {
		return err
	}
	acc, err := fetchAccount(base, w.Address())
	if err != nil {
		return err
	}
	tx := core.Transaction{From: w.Address(), Amount: opened.Value, Fee: fee, Nonce: acc.Nonce,
		Confidential: &core.ConfidentialOp{Kind: core.ConfUnshield, Commit: commit, Change: changeCommit, Proof: append(rp, op...)}}
	if err := tx.Sign(w); err != nil {
		return err
	}
	return postJSON(base+"/tx", tx)
}

func runConfBalance(args []string) {
	fs := flag.NewFlagSet("confidential balance", flag.ExitOnError)
	key := fs.String("key", "wallet.json", "key file")
	openings := fs.String("openings", "confidential.json", "opening file")
	_ = fs.Parse(args)
	w, err := loadWallet(*key)
	if err != nil {
		fmt.Println(err)
		return
	}
	o, ok := loadOpenings(*openings).get(w.Address())
	if !ok {
		fmt.Println("0")
		return
	}
	fmt.Println(core.FormatAmount(o.Value))
}

func runFrost(args []string) {
	if len(args) == 0 {
		fmt.Println("usage: dnas frost keygen|sign|address ...")
		return
	}
	switch args[0] {
	case "keygen":
		runFrostKeygen(args[1:])
	case "sign":
		runFrostSign(args[1:])
	case "address":
		runFrostAddress(args[1:])
	default:
		fmt.Println("usage: dnas frost keygen|sign|address ...")
	}
}

type frostGroupFile struct {
	Threshold int               `json:"threshold"`
	PublicKey string            `json:"public_key"`
	Shares    map[string]string `json:"share_pubkeys"`
}

type frostShareFile struct {
	ID     uint16 `json:"id"`
	Secret string `json:"secret"`
	Public string `json:"public"`
}

func runFrostKeygen(args []string) {
	fs := flag.NewFlagSet("frost keygen", flag.ExitOnError)
	threshold := fs.Int("threshold", 2, "signatures required")
	n := fs.Int("n", 3, "number of shares")
	dir := fs.String("o", "frost", "directory for the group and shares")
	_ = fs.Parse(args)
	group, shares, err := wallet.FrostKeygen(*threshold, *n)
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		fmt.Println(err)
		return
	}
	gf := frostGroupFile{Threshold: group.Threshold, PublicKey: hex.EncodeToString(group.PublicKey), Shares: map[string]string{}}
	for id, pub := range group.SharePubKeys {
		gf.Shares[fmt.Sprintf("%d", id)] = hex.EncodeToString(pub)
	}
	_ = writeJSONFile(*dir+"/group.json", gf)
	for _, sh := range shares {
		_ = writeJSONFile(fmt.Sprintf("%s/share-%d.json", *dir, sh.ID), frostShareFile{
			ID: sh.ID, Secret: hex.EncodeToString(sh.Secret), Public: hex.EncodeToString(sh.Public),
		})
	}
	fmt.Println(group.Address())
	fmt.Printf("trusted-dealer shares written under %s; the dealer must not keep them\n", *dir)
}

func runFrostAddress(args []string) {
	fs := flag.NewFlagSet("frost address", flag.ExitOnError)
	groupPath := fs.String("group", "frost/group.json", "group file")
	_ = fs.Parse(args)
	g, err := loadFrostGroup(*groupPath)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(g.Address())
}

func runFrostSign(args []string) {
	fs := flag.NewFlagSet("frost sign", flag.ExitOnError)
	groupPath := fs.String("group", "frost/group.json", "group file")
	shareList := fs.String("shares", "", "comma-separated share files")
	msg := fs.String("msg", "", "message to sign")
	_ = fs.Parse(args)
	if *shareList == "" || *msg == "" {
		fmt.Println("usage: dnas frost sign -group FILE -shares a,b -msg TEXT")
		return
	}
	g, err := loadFrostGroup(*groupPath)
	if err != nil {
		fmt.Println(err)
		return
	}
	var shares []wallet.FrostShare
	for _, path := range strings.Split(*shareList, ",") {
		sh, err := loadFrostShare(strings.TrimSpace(path))
		if err != nil {
			fmt.Println(err)
			return
		}
		shares = append(shares, sh)
	}
	sig, err := wallet.FrostSignLocal(g, shares, []byte(*msg))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(hex.EncodeToString(sig))
}

func loadFrostGroup(path string) (wallet.FrostGroup, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return wallet.FrostGroup{}, err
	}
	var f frostGroupFile
	if err := json.Unmarshal(data, &f); err != nil {
		return wallet.FrostGroup{}, err
	}
	pub, err := hex.DecodeString(f.PublicKey)
	if err != nil {
		return wallet.FrostGroup{}, err
	}
	g := wallet.FrostGroup{Threshold: f.Threshold, PublicKey: pub, SharePubKeys: map[uint16][]byte{}}
	for id, hx := range f.Shares {
		var n uint16
		fmt.Sscanf(id, "%d", &n)
		b, _ := hex.DecodeString(hx)
		g.SharePubKeys[n] = b
	}
	return g, nil
}

func loadFrostShare(path string) (wallet.FrostShare, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return wallet.FrostShare{}, err
	}
	var f frostShareFile
	if err := json.Unmarshal(data, &f); err != nil {
		return wallet.FrostShare{}, err
	}
	sec, err := hex.DecodeString(f.Secret)
	if err != nil {
		return wallet.FrostShare{}, err
	}
	pub, _ := hex.DecodeString(f.Public)
	return wallet.FrostShare{ID: f.ID, Secret: sec, Public: pub}, nil
}

func sealTo(recipientMont []byte, o wallet.Opening) ([]byte, error) {
	pub, err := ecdh.X25519().NewPublicKey(recipientMont)
	if err != nil {
		return nil, err
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(pub)
	if err != nil {
		return nil, err
	}
	blob, err := wallet.SealOpening(wallet.OpeningKey(shared), o)
	if err != nil {
		return nil, err
	}
	return append(eph.PublicKey().Bytes(), blob...), nil
}

func apiBase(api string) string {
	if strings.HasPrefix(api, "http://") || strings.HasPrefix(api, "https://") {
		return api
	}
	return "http://" + api
}
