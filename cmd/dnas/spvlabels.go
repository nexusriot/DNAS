package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// Labels, notes, and watch-only export.
//
// A light wallet that can only show addresses and amounts is an accounting tool
// missing the half that makes accounting useful: WHICH address, and WHY that
// payment. Labels and per-transaction notes are that half, and they are private
// client-side annotations — nothing here touches consensus or leaves the machine.
//
// The export is the other half of the same idea: a watch-only file carrying the
// addresses and their labels and NO key material, so a second machine can track
// the same accounts without being able to spend from them. HD derivation here is
// hardened (it needs the seed, see wallet/hd.go), so there is no extended public
// key to share — the address list IS the watch-only credential.

// watchOnlyVersion is the export format's version, so a future change can be
// detected rather than silently misread. Version 2 added the birth height and
// the optional signature; version 1 files still import.
const watchOnlyVersion = 2

// WatchOnlyExport is the portable, key-free view of a light wallet.
//
// It can be SIGNED with a key file (`export -key K`). The signature covers the
// whole list, so a file that passed through an untrusted place — an email, a
// shared drive — cannot have an address swapped for the attacker's without the
// import noticing. It is a message signature (wallet.SignMessage), domain-
// separated from transactions, so asking someone to sign an export cannot be
// turned into asking them to sign a payment.
type WatchOnlyExport struct {
	Version   int              `json:"version"`
	Network   string           `json:"network"`
	Addresses []WatchOnlyEntry `json:"addresses"`
	// BirthHeight is the lowest height any of these addresses can have been paid
	// at, so a restoring wallet need not scan below it. 0 means unknown.
	BirthHeight uint64 `json:"birth_height,omitempty"`
	Created     string `json:"created,omitempty"`
	// Signer and Signature are present when the export was signed: the signer's
	// public key (hex), the address it controls, and a message signature over
	// signedBytes().
	Signer        string `json:"signer,omitempty"`
	SignerAddress string `json:"signer_address,omitempty"`
	Signature     string `json:"signature,omitempty"`
}

// signedBytes is what an export's signature covers: the canonical JSON of the
// file with the signature itself left out.
func (e WatchOnlyExport) signedBytes() []byte {
	e.Signature = ""
	data, _ := json.Marshal(e)
	return data
}

// sign signs the export with w.
func (e *WatchOnlyExport) sign(w *wallet.Wallet) {
	e.Signer, e.SignerAddress, e.Signature = w.PublicKeyHex(), w.Address(), ""
	e.Signature = w.SignMessage(e.signedBytes())
}

// verify checks a signed export and returns the address that signed it ("" for
// an unsigned file).
func (e WatchOnlyExport) verify() (string, error) {
	if e.Signature == "" && e.Signer == "" {
		return "", nil
	}
	addr, err := wallet.VerifyMessage(e.Signer, e.Signature, e.signedBytes())
	if err != nil {
		return "", fmt.Errorf("the export's signature does not verify (altered after signing?): %w", err)
	}
	if e.SignerAddress != "" && e.SignerAddress != addr {
		return "", fmt.Errorf("the export claims signer %s but the key is %s", e.SignerAddress, addr)
	}
	return addr, nil
}

// WatchOnlyEntry is one watched address and what its owner calls it.
type WatchOnlyEntry struct {
	Address string `json:"address"`
	Label   string `json:"label,omitempty"`
}

// label returns an address's label, or "" if it has none.
func (sw *SPVWallet) label(addr string) string { return sw.Labels[addr] }

// setLabel names an address (an empty label removes the name). It does not
// require the address to be watched: labelling a counterparty you have not added
// is exactly how an address book gets built.
func (sw *SPVWallet) setLabel(addr, text string) error {
	// Normalized, not just validated: the hex spelling is case-insensitive to
	// the checksum but not to the ledger, so only the canonical form may be used.
	if canonical, err := wallet.NormalizeAddress(addr); err != nil {
		return err
	} else {
		addr = canonical
	}
	text = strings.TrimSpace(text)
	if text == "" {
		delete(sw.Labels, addr)
		return nil
	}
	if len(text) > maxAnnotationBytes {
		return fmt.Errorf("label too long (%d > %d bytes)", len(text), maxAnnotationBytes)
	}
	if sw.Labels == nil {
		sw.Labels = map[string]string{}
	}
	sw.Labels[addr] = text
	return nil
}

// setNote annotates one transaction (an empty note removes it).
func (sw *SPVWallet) setNote(txHash, text string) error {
	if len(txHash) != 64 {
		return errors.New("a transaction id is 64 hex characters")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		delete(sw.Notes, txHash)
		return nil
	}
	if len(text) > maxAnnotationBytes {
		return fmt.Errorf("note too long (%d > %d bytes)", len(text), maxAnnotationBytes)
	}
	if sw.Notes == nil {
		sw.Notes = map[string]string{}
	}
	sw.Notes[txHash] = text
	return nil
}

// maxAnnotationBytes bounds a label or note. They live in the wallet file, not
// on the chain, so this is only there to keep the file sane.
const maxAnnotationBytes = 256

// describe renders an address with its label, for display.
func (sw *SPVWallet) describe(addr string) string {
	if l := sw.label(addr); l != "" {
		return fmt.Sprintf("%s  (%s)", addr, l)
	}
	return addr
}

// exportWatchOnly builds the key-free export of everything this wallet watches.
func (sw *SPVWallet) exportWatchOnly() WatchOnlyExport {
	out := WatchOnlyExport{
		Version:   watchOnlyVersion,
		Network:   core.NetworkName(),
		Addresses: make([]WatchOnlyEntry, 0, len(sw.Addresses)),
		Created:   time.Now().UTC().Format(time.RFC3339),
	}
	// The birth height is the first block anything happened to a watched
	// address; with no history yet it is how far this wallet has scanned, since
	// nothing below that touched them either.
	birth := sw.Scanned
	for _, a := range sw.Addresses {
		out.Addresses = append(out.Addresses, WatchOnlyEntry{Address: a, Label: sw.label(a)})
		if st := sw.Balances[a]; st != nil {
			for _, e := range st.Entries {
				if e.Block < birth || birth == 0 {
					birth = e.Block
				}
			}
		}
	}
	out.BirthHeight = birth
	// Labels on addresses that are not watched (an address book of counterparties)
	// travel too — that is most of what makes the export worth having.
	extra := make([]string, 0, len(sw.Labels))
	for addr := range sw.Labels {
		if !sw.has(addr) {
			extra = append(extra, addr)
		}
	}
	sort.Strings(extra)
	for _, addr := range extra {
		out.Addresses = append(out.Addresses, WatchOnlyEntry{Address: addr, Label: sw.Labels[addr]})
	}
	return out
}

// importWatchOnly merges an export into this wallet: every address becomes
// watched and every label is adopted. It reports how many addresses were new.
// A file from another network is refused — the addresses would be meaningless
// and the resulting balances silently wrong.
func (sw *SPVWallet) importWatchOnly(exp WatchOnlyExport) (int, error) {
	if exp.Version < 1 || exp.Version > watchOnlyVersion {
		return 0, fmt.Errorf("unsupported watch-only format version %d (this build reads 1..%d)", exp.Version, watchOnlyVersion)
	}
	if _, err := exp.verify(); err != nil {
		return 0, err
	}
	if exp.Network != "" && exp.Network != core.NetworkName() {
		return 0, fmt.Errorf("this file is for the %s network, not %s", exp.Network, core.NetworkName())
	}
	added := 0
	for _, e := range exp.Addresses {
		// Normalized, not just validated: the hex spelling is case-insensitive to
		// the checksum but not to the ledger, so only the canonical form may be used.
		if canonical, err := wallet.NormalizeAddress(e.Address); err != nil {
			return added, fmt.Errorf("invalid address %q: %w", e.Address, err)
		} else {
			e.Address = canonical
		}
		if sw.addAddress(e.Address) {
			added++
		}
		if e.Label != "" {
			if err := sw.setLabel(e.Address, e.Label); err != nil {
				return added, err
			}
		}
	}
	return added, nil
}

// writeWatchOnly saves an export to a file, signed with signer when one is
// given.
func (sw *SPVWallet) writeWatchOnly(path string, signer *wallet.Wallet) error {
	exp := sw.exportWatchOnly()
	if signer != nil {
		exp.sign(signer)
	}
	data, err := json.MarshalIndent(exp, "", "  ")
	if err != nil {
		return err
	}
	// Addresses and labels are not secret, but they are private bookkeeping.
	return wallet.WriteFileAtomic(path, append(data, '\n'), 0o600)
}

// readWatchOnlyFile parses an export without merging it.
func readWatchOnlyFile(path string) (WatchOnlyExport, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return WatchOnlyExport{}, err
	}
	var exp WatchOnlyExport
	if err := json.Unmarshal(data, &exp); err != nil {
		return WatchOnlyExport{}, fmt.Errorf("%s is not a watch-only export: %w", path, err)
	}
	return exp, nil
}

// readWatchOnly loads an export from a file and merges it in.
func (sw *SPVWallet) readWatchOnly(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var exp WatchOnlyExport
	if err := json.Unmarshal(data, &exp); err != nil {
		return 0, fmt.Errorf("%s is not a watch-only export: %w", path, err)
	}
	return sw.importWatchOnly(exp)
}
