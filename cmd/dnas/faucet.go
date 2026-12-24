package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/nexusriot/DNAS/node"
	"github.com/nexusriot/DNAS/wallet"
)

// runFaucet implements `dnas faucet [-api URL] -address ADDR`: ask a node to
// send you coin. It only works against a testnet or regtest node whose operator
// enabled the faucet — a mainnet node refuses, and says so.
//
// With no -address it reads one from a wallet key file, so the common case is
// `dnas faucet` and nothing else.
func runFaucet(args []string) {
	fs := flag.NewFlagSet("faucet", flag.ExitOnError)
	apiAddr := fs.String("api", "localhost:8080", "node HTTP API address")
	addr := fs.String("address", "", "address to fund (default: the address of -wallet)")
	walletPath := fs.String("wallet", "wallet.json", "wallet key file to read the address from")
	_ = fs.Parse(args)

	target := *addr
	if target == "" {
		w, err := loadWallet(*walletPath)
		if err != nil {
			log.Fatalf("no -address given and %s could not be read: %v", *walletPath, err)
		}
		target = w.Address()
	}
	// Normalized, not just validated: the hex spelling is case-insensitive to
	// the checksum but not to the ledger, so only the canonical form may be used.
	if canonical, err := wallet.NormalizeAddress(target); err != nil {
		log.Fatalf("invalid address: %v", err)
	} else {
		target = canonical
	}

	base := ensureHTTP(*apiAddr)
	var res struct {
		Hash      string `json:"hash"`
		To        string `json:"to"`
		AmountFmt string `json:"amount_fmt"`
		Cooldown  string `json:"cooldown"`
	}
	// The faucet is the one command routinely pointed at SOMEONE ELSE'S node — a
	// public testnet's — while DNAS_API_TOKEN holds the key to one's own. So the
	// token goes only to a node on this machine; a remote faucet that wants a
	// token is the operator's own, and `dnas send` funds from it just as well.
	req := map[string]string{"address": target}
	// A faucet that wants proof of work hands out a challenge; one that does not
	// (regtest, or a node too old to know about it) answers 0 bits or 404, and
	// the request goes without.
	if ch, ok := fetchFaucetChallenge(base); ok && ch.Bits > 0 {
		fmt.Printf("solving the faucet's proof of work (%d bits)...\n", ch.Bits)
		started := time.Now()
		req["challenge"] = ch.Challenge
		req["nonce"] = node.SolveFaucetPoW(ch.Challenge, target, ch.Bits)
		fmt.Printf("solved in %s\n", time.Since(started).Round(time.Millisecond))
	}
	if err := postJSONInto(base+"/faucet", req, &res, isLoopback(*apiAddr)); err != nil {
		log.Fatalf("faucet: %v", err)
	}
	fmt.Printf("faucet sent %s to %s (%s)\n", res.AmountFmt, res.To, short(res.Hash))
	fmt.Printf("one payout per %s per address and per requester\n", res.Cooldown)
	// Not against *apiAddr: a hosted faucet (-faucetlisten) serves only the
	// faucet routes, so the proof request would get a 404. Any synced node can
	// verify it.
	fmt.Printf("watch it confirm (against your own node's API): dnas spv -api <node-api> verify %s\n", res.Hash)
}

// fetchFaucetChallenge asks a faucet for a proof-of-work challenge. ok is false
// when the node offers none (an older node, or no faucet), in which case the
// claim is sent without one and the node's answer says what went wrong.
func fetchFaucetChallenge(base string) (node.FaucetChallenge, bool) {
	var ch node.FaucetChallenge
	resp, err := spvHTTP.Get(base + "/faucet/challenge")
	if err != nil {
		return ch, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ch, false
	}
	if err := json.NewDecoder(resp.Body).Decode(&ch); err != nil {
		return ch, false
	}
	return ch, true
}

// postJSONInto is postJSON that also decodes the node's reply. postJSON discards
// the body, which is fine for a submission but not for a request whose answer is
// the point. withToken says whether DNAS_API_TOKEN may be sent to this node.
func postJSONInto(url string, body, out any, withToken bool) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := os.Getenv("DNAS_API_TOKEN"); tok != "" && withToken {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := spvHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&e)
		if e.Error != "" {
			return fmt.Errorf("%s: %s", resp.Status, e.Error)
		}
		return fmt.Errorf("%s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
