package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/nexusriot/DNAS/wallet"
)

// `dnas backup verify`: a restore rehearsal that writes nothing.
//
// `backup save` already reads the bundle back before it says it worked. That
// proves the file decrypts on the day it was written; it does not prove, a year
// later, that the bundle on the USB stick is still the right one, that the
// passphrase you remember is the passphrase it takes, or that each key inside
// still opens. Finding that out during a real restore is finding it out too
// late. This runs every step of a restore — decrypt, check names, parse each
// key file and derive its address — and stops short of writing a byte.

// bundleCheck is the verdict on one file in a bundle.
type bundleCheck struct {
	Name    string
	Detail  string
	Problem bool
}

// verifyBundle checks every file in a decrypted bundle. walletPass, when set,
// is tried on encrypted key files so they are proven to open too.
func verifyBundle(b backupBundle, walletPass string) []bundleCheck {
	var out []bundleCheck
	for _, name := range sortedNames(b) {
		content := []byte(b.Files[name])
		c := bundleCheck{Name: name}
		var probe struct {
			Seed       string `json:"seed"`
			Ciphertext string `json:"ciphertext"`
			Salt       string `json:"salt"`
		}
		isJSON := json.Unmarshal(content, &probe) == nil
		switch {
		case !safeBackupName(name):
			c.Detail, c.Problem = "not a plain file name; a restore would refuse it", true
		case isJSON && probe.Seed != "":
			w, err := wallet.ParseKeyFile(content, "")
			if err != nil {
				c.Detail, c.Problem = "key file does NOT open: "+err.Error(), true
			} else {
				c.Detail = "key file, opens: " + w.Address()
				w.Wipe()
			}
		case isJSON && probe.Ciphertext != "" && probe.Salt != "":
			if walletPass == "" {
				c.Detail = "encrypted key file (not opened: set DNAS_WALLET_PASSPHRASE to check it too)"
				break
			}
			w, err := wallet.ParseKeyFile(content, walletPass)
			if err != nil {
				c.Detail, c.Problem = "encrypted key file does NOT open with DNAS_WALLET_PASSPHRASE: "+err.Error(), true
			} else {
				c.Detail = "encrypted key file, opens: " + w.Address()
				w.Wipe()
			}
		case strings.HasSuffix(name, ".json") && !isJSON:
			c.Detail, c.Problem = "not valid JSON", true
		default:
			c.Detail = fmt.Sprintf("%d bytes", len(content))
		}
		out = append(out, c)
	}
	return out
}

func backupVerify(args []string) {
	fs := flag.NewFlagSet("backup verify", flag.ExitOnError)
	in := fs.String("in", "dnas-backup.json", "bundle to check")
	_ = fs.Parse(args)
	pass, err := backupPassphrase(false)
	if err != nil {
		log.Fatal(err)
	}
	bundle, err := readBackup(*in, pass)
	if err != nil {
		log.Fatalf("%s: %v", *in, err)
	}
	fmt.Printf("%s decrypts: %d file(s), taken on %s\n", *in, len(bundle.Files), bundle.Network)
	bad := 0
	for _, c := range verifyBundle(bundle, os.Getenv("DNAS_WALLET_PASSPHRASE")) {
		mark := "ok "
		if c.Problem {
			mark = "BAD"
			bad++
		}
		fmt.Printf("  [%s] %s: %s\n", mark, c.Name, c.Detail)
	}
	if bad > 0 {
		log.Fatalf("%d file(s) in this backup would not restore cleanly", bad)
	}
	fmt.Println("restore rehearsal passed; nothing was written")
}
